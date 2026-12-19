package runner

// This file gives a code step that uses AWS a credential broker principal of
// its own (D4): before the box runs, a principal bound to the box's name
// (step-<the box's hex>, the id of its egress principal too) that may mint
// only for the connection(s) the step's sources resolved to, with the
// allow-list policy of the actions those sources declare; the box gets the
// broker's way to it (its socket on Linux, its token, the AWS tools' config);
// after the box is gone the principal is ended, on every path. An agent step,
// and a code step with no AWS source, never get one.

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
)

// StepAWS is one AWS connection a code step's sources resolved to in its
// project, the actions those sources declare, and whether the connection can
// be narrowed to them (false: sso_direct, §8 layer 2 known limit).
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
	TTL      time.Duration
}

// StepBroker is what a code step that uses AWS needs of the credential
// broker. NewServiceBroker is the real one.
type StepBroker interface {
	// StepAccess registers the step's principal and returns the box's way to
	// it. On error nothing is held.
	StepAccess(g BrokerGrant) (stepbox.BrokerAccess, error)
	// EndStep ends the principal and releases what StepAccess took; once the
	// box is gone.
	EndStep(id string)
	// SignedOut names, sorted, the connections the broker flagged as waiting on a
	// sign-in because a mint of this principal found the host's SSO login over.
	// Read it after the box is gone and before EndStep, which forgets it.
	SignedOut(id string) []string
}

// reasonNoBroker is the need_unmet reason of an AWS step refused because no
// credential broker is running.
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
}

// NewServiceBroker is the StepBroker of a running broker (its hooks) and the
// reader of a project's named AWS connections (conns). nil when either is
// missing: then every step that uses AWS is refused.
func NewServiceBroker(h broker.Hooks, conns func(project string) ([]config.AWSConnection, error)) StepBroker {
	if h.B == nil || conns == nil {
		return nil
	}
	return &serviceBroker{h: h, conns: conns, accountOf: ConnAccount}
}

// StepAccess resolves each connection by name in the project's config, read
// now. A connection that is gone, or whose kind or account is not the one the
// step's needs were resolved with, is refused (stepConns).
func (s *serviceBroker) StepAccess(g BrokerGrant) (stepbox.BrokerAccess, error) {
	all, err := s.conns(g.Project)
	if err != nil {
		return stepbox.BrokerAccess{}, err
	}
	scs, err := stepConns(all, g.AWS, s.accountOf)
	if err != nil {
		return stepbox.BrokerAccess{}, err
	}
	if err := s.signedIn(scs); err != nil {
		return stepbox.BrokerAccess{}, err
	}
	ms, env, err := s.h.StepAccess(broker.StepGrant{ID: g.ID, Box: g.Box, Instance: g.Instance, Conns: scs, TTL: g.TTL})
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

// SignedOutError: a connection the step needs has a host sign-in that has
// lapsed (E4). The run ends auth at this step, with no retry: another attempt
// meets the same token. The person signs in on the Credentials screen.
type SignedOutError struct{ Connection string }

func (e *SignedOutError) Error() string {
	return fmt.Sprintf("runner: the AWS sign-in of connection %q has expired", e.Connection)
}

// signInReadTimeout bounds the local read of one connection's token cache.
const signInReadTimeout = 2 * time.Second

// signedIn refuses a grant for a connection whose sign-in is expired (cannot be
// renewed) or was never made. A renewable one passes: the SDK refreshes it when
// the mint asks. Anything it cannot tell (an unreadable cache, a profile the
// config lacks) passes too, so the mint says what is wrong.
func (s *serviceBroker) signedIn(scs []broker.StepConn) error {
	read := s.signIn
	if read == nil {
		read = broker.SignInOfConn
	}
	for _, sc := range scs {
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

// openBroker gives a code step that uses AWS its broker principal, bound to
// the box name the step will run under, with a TTL of the step's limit plus
// grantGrace (the egress principal's). id is "" when the step uses no AWS
// (nothing to end). ok is false when the step must not start: need_unmet
// with no broker, crash when the broker refuses the grant.
func (e *CodeExecutor) openBroker(cs CodeStep, boxName string, limit time.Duration) (ba *stepbox.BrokerAccess, id string, o Outcome, ok bool) {
	if len(cs.AWS) == 0 {
		return nil, "", Outcome{}, true
	}
	if e.broker == nil {
		return nil, "", Outcome{Class: ClassNeedUnmet, Reason: reasonNoBroker, Err: errNoBroker}, false
	}
	id = "step-" + strings.TrimPrefix(boxName, stepbox.NamePrefix)
	aws := make([]StepAWS, len(cs.AWS))
	for i, a := range cs.AWS {
		aws[i] = StepAWS{Connection: a.Connection, Actions: slices.Clone(a.Actions), Narrowed: a.Narrowed, Ack: a.Ack, AccountID: a.AccountID}
	}
	access, err := e.broker.StepAccess(BrokerGrant{ID: id, Box: boxName, Instance: cs.Instance.ID,
		Project: cs.Instance.Project, AWS: aws, TTL: stepTTL(limit)})
	if err != nil {
		var out *SignedOutError
		if errors.As(err, &out) {
			// The person's sign-in lapsed: an auth failure, never retried (E4).
			return nil, "", Outcome{Class: ClassAuth, Reason: signedOutReason(out.Connection), Err: err}, false
		}
		return nil, "", Outcome{Class: ClassCrash, Reason: "the step's AWS access could not be set up", Err: err}, false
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

// closeBroker ends a step's broker principal once its box is gone, and returns
// the connections the broker found signed out while the step ran (read before
// the principal is forgotten).
func (e *CodeExecutor) closeBroker(id string) (signedOut []string) {
	if id == "" {
		return nil
	}
	signedOut = e.broker.SignedOut(id)
	e.broker.EndStep(id)
	return signedOut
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
	if o.OK() || len(signedOut) == 0 {
		return o
	}
	switch o.Class {
	case ClassCrash, ClassTimeout, ClassMissingFile:
		return Outcome{Class: ClassAuth, Reason: signedOutReason(signedOut...), Err: o.Err}
	}
	return o
}

// notNarrowed: some connection the step may mint for cannot be limited to its
// actions (the step row's narrowed = 0).
func notNarrowed(aws []StepAWS) bool {
	return slices.ContainsFunc(aws, func(a StepAWS) bool { return !a.Narrowed })
}
