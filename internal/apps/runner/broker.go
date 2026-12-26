package runner

// This file gives a code step that uses AWS or GitHub a credential broker
// principal of its own (D4): before the box runs, a principal bound to the box's
// name (step-<the box's hex>, the id of its egress principal too) that may mint
// only for the connection(s) the step's sources resolved to, with the
// allow-list policy of the actions those sources declare, and for the owners on
// GitHub that github.go reads from them; the box gets the broker's way to it (its
// socket on Linux, its token, the AWS tools' config); after the box is gone the
// principal is ended, on every path. An agent step, and a code step with no such
// source, never get one.

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

// StepAWS is one AWS connection a code step's sources resolved to in its
// project, the actions those sources declare, and whether the connection narrows
// to them by itself (false: sso_direct, which only AWS can narrow afterwards; the
// audit rows of its credentials say whether it did).
type StepAWS struct {
	Connection string
	Actions    []string
	Narrowed   bool
	// Ack is the digest of the connection's full-access acknowledgement the
	// app instance accepted for it (needs: SourceState.Acked), "" for none.
	Ack string
	// AccountID is the AWS account the step's needs resolved the connection
	// to (the one the person confirmed): the grant refuses a connection that
	// points at another one by then.
	AccountID string
}

// BrokerGrant is what one code step's broker principal may mint.
type BrokerGrant struct {
	ID       string // step-<16 hex>, the box name's hex
	Box      string // ab-step-<16 hex>
	Instance string // the app instance id: the audit actor app:<id>
	Project  string // whose connections the AWS names are
	AWS      []StepAWS
	GitHub   []StepGitHub // the owners it may read
	TTL      time.Duration
	// Approval is what the run was claimed under (CodeStep.Approval).
	Approval broker.StepApproval
}

// StepBroker is what a code step that uses AWS or GitHub needs of the credential
// broker. NewServiceBroker is the real one.
type StepBroker interface {
	// StepAccess registers the step's principal and returns the box's way to
	// it. On error nothing is held.
	StepAccess(g BrokerGrant) (stepbox.BrokerAccess, error)
	// EndStep ends the principal and releases what StepAccess took; once the
	// box is gone. Hold no lock: it waits for GitHub to revoke the step's tokens,
	// about two seconds at most.
	EndStep(id string)
	// SignedOut names, sorted, the connections the broker flagged as waiting on a
	// sign-in because a mint of this principal found the host's SSO login over.
	// Read it after the box is gone and before EndStep, which forgets it.
	SignedOut(id string) []string
	// Refused is why the approval refused this principal a credential, or why one
	// could not be limited as the approval says (*broker.NarrowingError) or made for
	// the app's own role (*broker.AppRoleError), or GitHub gave none
	// (*broker.GitHubGrantError), and it got none since; nil when none of these
	// happened. The box is told nothing of it. Read it when SignedOut is read.
	Refused(id string) error
	// NotLimited says whether this principal got a credential that was not limited
	// to the step's actions. Read it when SignedOut is read.
	NotLimited(id string) bool
}

// reasonNoBroker is the need_unmet reason of an AWS or GitHub step refused because
// no credential broker is running.
const reasonNoBroker = "the credential broker is not available"

// serviceBroker is StepBroker over the running broker's hooks and the reader
// of a project's AWS connections as its config defines them now.
type serviceBroker struct {
	h     broker.Hooks
	conns func(project string) ([]config.AWSConnection, error)
	// accountOf is the account a connection mints for now (ConnAccount).
	accountOf func(config.AWSConnection) (string, error)
	// signIn reads a connection's host sign-in (a local read of the token
	// cache, no network); a seam for tests.
	signIn func(ctx context.Context, c config.AWSConnection, now time.Time) broker.SignIn
	// mayScope: AWS may be asked to limit the credential of an sso_direct
	// connection. One whose approval says it is limited is limited without it too.
	mayScope bool
}

// NewServiceBroker is the StepBroker of a running broker (its hooks) and the
// reader of a project's named AWS connections (conns). nil when either is
// missing: then every step that uses AWS or GitHub is refused. mayScope is the
// setting apps_scoped_sso.
func NewServiceBroker(h broker.Hooks, conns func(project string) ([]config.AWSConnection, error), mayScope bool) StepBroker {
	if h.B == nil || conns == nil {
		return nil
	}
	return &serviceBroker{h: h, conns: conns, accountOf: ConnAccount, mayScope: mayScope}
}

// StepAccess resolves each connection by name in the project's config, read
// now. A connection that is gone, or whose kind or account is not the one the
// step's needs were resolved with, is refused (stepConns). An owner on GitHub is
// not read again here: the project was read for this attempt (run.readNeeds), and the
// approval and the App's client id are asked at every token.
func (s *serviceBroker) StepAccess(g BrokerGrant) (stepbox.BrokerAccess, error) {
	owners, err := brokerGitHub(g.GitHub)
	if err != nil {
		return stepbox.BrokerAccess{}, err
	}
	var all []config.AWSConnection
	if len(g.AWS) > 0 {
		if all, err = s.conns(g.Project); err != nil {
			return stepbox.BrokerAccess{}, err
		}
	}
	scs, err := stepConns(all, g.AWS, s.accountOf)
	if err != nil {
		return stepbox.BrokerAccess{}, err
	}
	// As the approval says now, and nothing else: one whose own role cannot be used
	// does not start, and does not get the person's sign-in instead.
	for i, sc := range scs {
		if scs[i].Unattended, err = s.h.AppRole(g.ID, g.Approval.RequestID, sc.Conn.Name); err != nil {
			return stepbox.BrokerAccess{}, approvalError(err, g.Approval.Ends)
		}
	}
	if err := s.signedIn(scs); err != nil {
		return stepbox.BrokerAccess{}, err
	}
	for i := range scs {
		scs[i].MayScope = s.mayScope && scs[i].Conn.SSODirect()
	}
	ms, env, err := s.h.StepAccess(broker.StepGrant{ID: g.ID, Box: g.Box, Instance: g.Instance, Conns: scs, GitHub: owners, TTL: g.TTL, Approval: g.Approval})
	if errors.Is(err, permission.ErrEnded) || errors.Is(err, permission.ErrNotApproved) {
		return stepbox.BrokerAccess{}, approvalError(err, g.Approval.Ends) // it ended since the step was let start
	}
	if err != nil {
		return stepbox.BrokerAccess{}, err
	}
	return stepbox.BrokerAccess{Mounts: ms, Env: env}, nil
}

func (s *serviceBroker) EndStep(id string) { s.h.EndStep(id) }

// SignedOut is the broker's own record for the principal (Hooks.AWSConnState).
func (s *serviceBroker) SignedOut(id string) []string {
	names := slices.Sorted(maps.Keys(s.h.AWSConnState(id)))
	return names
}

func (s *serviceBroker) Refused(id string) error { return s.h.StepRefused(id) }

func (s *serviceBroker) NotLimited(id string) bool { return s.h.StepNotLimited(id) }

// SignedOutError: a connection the step needs has a host sign-in that has
// lapsed (E4). The run ends auth at this step, with no retry: another attempt
// meets the same token. The person signs in on the Credentials screen.
type SignedOutError struct{ Connection string }

func (e *SignedOutError) Error() string {
	return fmt.Sprintf("runner: the AWS sign-in of connection %q has expired", e.Connection)
}

// ApprovalError: the approval of the app does not let a step start, or does not let
// it have a credential, or GitHub gave it none. The run ends need_unmet with Reason,
// which is for the person; there is no retry, since only the person can change the
// answer.
type ApprovalError struct {
	Reason string
	Err    error // why, for errors.Is and the log
}

func (e *ApprovalError) Error() string {
	why := e.Reason
	if e.Err != nil {
		why = e.Err.Error()
	}
	return fmt.Sprintf("runner: the step was refused: %q", why) // quoted: it can hold what AWS or GitHub answered
}

func (e *ApprovalError) Unwrap() error { return e.Err }

// approvalError puts the person's words to why the approval refused (apps.Refused):
// from the error itself, never from what the audit called it. ends is the end of
// the approval, zero when it has none.
func approvalError(err error, ends time.Time) *ApprovalError {
	var why *apps.Refusal
	errors.As(apps.Refused(err, ends), &why)
	return &ApprovalError{Reason: why.Words, Err: err}
}

// outcome is the end of a step the approval refused.
func (e *ApprovalError) outcome() Outcome {
	return Outcome{Class: ClassNeedUnmet, Reason: e.Reason, Err: e}
}

// signInReadTimeout bounds the local read of one connection's token cache.
const signInReadTimeout = 2 * time.Second

// signedIn refuses a grant for a connection whose sign-in is expired (cannot be
// renewed) or was never made. A renewable one passes: the SDK refreshes it when
// the mint asks. Anything it cannot tell (an unreadable cache, a profile the
// config lacks) passes too, so the mint says what is wrong. Nobody signs in to a
// connection the step opens with the app's own role.
func (s *serviceBroker) signedIn(scs []broker.StepConn) error {
	read := s.signIn
	if read == nil {
		read = broker.SignInOfConn
	}
	for _, sc := range scs {
		if sc.Unattended != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), signInReadTimeout)
		st := read(ctx, sc.Conn, time.Now())
		cancel()
		if st.State == broker.SignInExpired || st.State == broker.SignInNever {
			return &SignedOutError{Connection: sc.Conn.Name}
		}
	}
	return nil
}

// stepConns resolves each of a step's connections by name in all (the
// project's connections now). A connection that is gone, whose kind is not
// the one the step's needs were resolved with (so its row would say narrowed
// when it is not), or whose account (accountOf) is not the confirmed one, is
// refused.
func stepConns(all []config.AWSConnection, aws []StepAWS, accountOf func(config.AWSConnection) (string, error)) ([]broker.StepConn, error) {
	var scs []broker.StepConn
	for _, a := range aws {
		c, ok := config.AWSConnByName(all, a.Connection)
		if !ok {
			return nil, fmt.Errorf("runner: the AWS connection %q is no longer in this project", a.Connection)
		}
		if c.SSODirect() == a.Narrowed {
			return nil, fmt.Errorf("runner: the AWS connection %q changed kind since the step's needs were read", a.Connection)
		}
		// The account too (I1/N1): the needs were checked against the
		// confirmed hash on an earlier read of the project, and the
		// connection may point elsewhere by now (a checker's retry reuses
		// that read minutes later).
		if a.AccountID == "" {
			return nil, fmt.Errorf("runner: the AWS connection %q has no confirmed account", a.Connection)
		}
		if acct, err := accountOf(c); err != nil || acct != a.AccountID {
			return nil, fmt.Errorf("runner: the AWS connection %q now points at another AWS account than the one confirmed for this app, or its account cannot be read", a.Connection)
		}
		sc := broker.StepConn{Conn: c, Actions: slices.Clone(a.Actions)}
		// The instance's acceptance holds only for the acknowledgement it
		// accepted: one given since (a wider set, or the same again) is not it.
		// c is AWSConnByName's deep copy, so its acknowledgement is the grant's own.
		if fa := c.FullAccessAck; a.Ack != "" && c.SSODirect() && fa != nil && subtle.ConstantTimeCompare([]byte(fa.Digest()), []byte(a.Ack)) == 1 {
			sc.Ack = fa
		}
		scs = append(scs, sc)
	}
	return scs, nil
}

// ConnAccount is the AWS account a connection mints for now: its role's on
// assume_role, its source profile's sso_account_id on sso_direct (read from
// the host's AWS files, as the broker's read-only gate reads it). The needs
// adapter (cmd/culibox) fills needs.AWSConn.AccountID with it too, so the
// account a person confirms and the one a step's grant checks (stepConns) come
// from one derivation (N1); a second one that drifted would refuse every AWS
// step.
func ConnAccount(c config.AWSConnection) (string, error) {
	if !c.SSODirect() {
		if a := awsscope.AccountOf(c.RoleARN); a != "" {
			return a, nil
		}
		return "", fmt.Errorf("runner: the AWS connection %q names no account in its role", c.Name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), accountReadTimeout)
	defer cancel()
	return broker.SSOAccountOf(ctx, c.SourceProfile)
}

// accountReadTimeout bounds reading an sso_direct connection's account from
// the host's AWS files where the SDK honours a context. The SDK's file open
// does not; what keeps that from hanging is that it is only given regular
// files of a bounded size (awshost.CheckedSharedFiles).
const accountReadTimeout = 2 * time.Second

// errNoBroker: the runner was given no broker.
var errNoBroker = errors.New("runner: no credential broker")

// openBroker gives a code step that uses AWS or GitHub its broker principal, bound
// to the box name the step will run under, with a TTL of the step's limit plus
// grantGrace (the egress principal's). id is "" when the step uses neither
// (nothing to end). ok is false when the step must not start: need_unmet
// with no broker or when the approval ended, crash when the broker refuses the
// grant for another reason.
func (e *CodeExecutor) openBroker(cs CodeStep, boxName string, limit time.Duration) (ba *stepbox.BrokerAccess, id string, o Outcome, ok bool) {
	if len(cs.AWS) == 0 && len(cs.GitHub) == 0 {
		return nil, "", Outcome{}, true
	}
	if e.broker == nil {
		return nil, "", Outcome{Class: ClassNeedUnmet, Reason: reasonNoBroker, Err: errNoBroker}, false
	}
	id = principalID(boxName)
	aws := make([]StepAWS, len(cs.AWS))
	for i, a := range cs.AWS {
		aws[i] = StepAWS{Connection: a.Connection, Actions: slices.Clone(a.Actions), Narrowed: a.Narrowed, Ack: a.Ack, AccountID: a.AccountID}
	}
	access, err := e.broker.StepAccess(BrokerGrant{ID: id, Box: boxName, Instance: cs.Instance.ID,
		Project: cs.Instance.Project, AWS: aws, GitHub: cs.GitHub, TTL: stepTTL(limit), Approval: cs.Approval})
	if err != nil {
		var no *ApprovalError
		if errors.As(err, &no) {
			return nil, "", no.outcome(), false
		}
		var out *SignedOutError
		if errors.As(err, &out) {
			// The person's sign-in lapsed: an auth failure, never retried (E4).
			return nil, "", Outcome{Class: ClassAuth, Reason: signedOutReason(out.Connection), Err: err}, false
		}
		what := "AWS"
		if len(cs.AWS) == 0 {
			what = "GitHub"
		}
		return nil, "", Outcome{Class: ClassCrash, Reason: "the step's " + what + " access could not be set up", Err: err}, false
	}
	return &access, id, Outcome{}, true
}

// signedOutReason is the step's words when an AWS connection's sign-in is over.
func signedOutReason(conns ...string) string {
	q := make([]string, len(conns))
	for i, c := range conns {
		q[i] = fmt.Sprintf("%q", c)
	}
	return fmt.Sprintf("the AWS sign-in of connection %s has expired: sign in again, then the next run will work", strings.Join(q, ", "))
}

// brokerEnd is what the broker says of a step's principal when it ends: the
// connections it found signed out while the step ran, why the step was refused a
// credential, if it was, and whether it got one that was not limited.
type brokerEnd struct {
	signedOut  []string
	refused    error
	notLimited bool
}

// runBox runs the box of a step and then ends its broker principal, before anything
// else of the run goes on. The principal ends when Run panics too: the GitHub tokens
// it was given work until it does.
func (e *CodeExecutor) runBox(ctx context.Context, f *stepbox.Folder, s stepbox.Step, brokerID string) (res stepbox.Result, end brokerEnd, err error) {
	if brokerID != "" {
		defer func() { end = e.closeBroker(brokerID) }()
	}
	res, err = e.box.Run(ctx, f, s)
	return res, end, err
}

// closeBroker ends principal id. What the broker says of it is read first: it is
// forgotten then.
func (e *CodeExecutor) closeBroker(id string) brokerEnd {
	defer e.broker.EndStep(id)
	return brokerEnd{signedOut: e.broker.SignedOut(id), refused: e.broker.Refused(id), notLimited: e.broker.NotLimited(id)}
}

// refusedOutcome turns the failure of a step into need_unmet, in words, when it was
// refused a credential while it ran: by the approval, which ended, was stopped, or
// does not allow that credential, or by GitHub. As with signedOutOutcome, a step
// that succeeded without it keeps its success, and the caller does not ask for one
// CuliBox stopped.
func refusedOutcome(o Outcome, refused error, ends time.Time) Outcome {
	if refused == nil || !gaveUp(o) {
		return o
	}
	return approvalError(refused, ends).outcome()
}

// gaveUp says whether o is the step's own tool failing, as one does that gets no
// credential.
func gaveUp(o Outcome) bool {
	return o.Class == ClassCrash || o.Class == ClassTimeout || o.Class == ClassMissingFile
}

// signedOutOutcome turns the failure of a step into auth when the broker found
// a connection of its principal signed out: a sign-in that ended mid-step, or
// one that reads as renewable and cannot be (an ended IAM Identity Center
// session still leaves a refresh token). The step's own failure is what the
// person would otherwise see, a crash. A budget stop, a need that is unmet and
// a failure that is not the tool giving up stay as they are. The caller does
// not ask for a step CuliBox stopped (stepbox.Result.Stopped, or the run's
// context cancelled): under R19 a stop is not a refused answer.
func signedOutOutcome(o Outcome, signedOut []string) Outcome {
	if len(signedOut) == 0 || !gaveUp(o) {
		return o
	}
	return Outcome{Class: ClassAuth, Reason: signedOutReason(signedOut...), Err: o.Err}
}

// notNarrowed: some connection the step may mint for does not limit its
// credentials to the step's actions by itself (the step row's narrowed = 0 while
// it runs).
func notNarrowed(aws []StepAWS) bool {
	return slices.ContainsFunc(aws, func(a StepAWS) bool { return !a.Narrowed })
}
