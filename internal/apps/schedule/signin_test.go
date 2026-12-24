package schedule

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

const signInID = "aaaaaaaaaaaaaaa1"

// signs is the fake host sign-in: what each connection reads as, and the
// renewals asked for. Nothing here calls AWS.
type signs struct {
	mu       sync.Mutex
	state    map[string]broker.SignIn // by connection name
	renewed  []string
	renewErr error
	reads    int
	hold     chan struct{} // renew blocks on it when set
	inRenew  chan struct{} // one value when a renew started
	conns    []config.AWSConnection
	afterOK  *broker.SignIn // what a worked renew leaves in the cache
}

func (g *signs) set(name string, s broker.SignIn) {
	g.mu.Lock()
	g.state[name] = s
	g.mu.Unlock()
}

func (g *signs) config(r *rig) Config {
	return Config{
		SignInConns: func(store.Instance) ([]config.AWSConnection, error) { return g.conns, nil },
		SignInRead: func(_ context.Context, c config.AWSConnection, _ time.Time) broker.SignIn {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.reads++
			return g.state[c.Name]
		},
		SignInRenew: func(_ context.Context, c config.AWSConnection) error {
			if g.inRenew != nil {
				g.inRenew <- struct{}{}
			}
			if g.hold != nil {
				<-g.hold
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			g.renewed = append(g.renewed, c.Name)
			if g.renewErr == nil && g.afterOK != nil {
				g.state[c.Name] = *g.afterOK
			}
			return g.renewErr
		},
	}
}

func (g *signs) renewals() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.renewed...)
}

func conn(name, profile string) config.AWSConnection {
	return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: profile}}
}

// signRig is a rig 10 hours before Monday 07:00 with one instance and one
// connection "sbx" whose source profile is "host-sbx".
func signRig(t *testing.T, st broker.SignIn) (*rig, *signs) {
	t.Helper()
	r := newRig(t, "skip", mon7.Add(-10*time.Hour))
	r.addInstance(signInID, "p", mon7.Add(-6*24*time.Hour))
	g := &signs{state: map[string]broker.SignIn{"sbx": st}, conns: []config.AWSConnection{conn("sbx", "host-sbx")}}
	r.sch = r.newScheduler(g.config(r))
	return r, g
}

func signedUntil(t time.Time) broker.SignIn { return broker.SignIn{State: broker.SignedIn, Until: t} }

func signAudits(r *rig) []broker.CredEvent {
	var out []broker.CredEvent
	for _, e := range r.audit.events() {
		if e.Action == apps.ActionSignInNeeded {
			out = append(out, e)
		}
	}
	return out
}

// A connection signed in through the slot needs nothing: no renew, no
// problem, no audit row.
func TestPreCheckSignedInNoop(t *testing.T) {
	r, g := signRig(t, signedUntil(mon7.Add(time.Hour)))
	r.sch.CheckSignIns(context.Background())
	if got := g.renewals(); len(got) != 0 {
		t.Fatalf("renewed %v; want nothing", got)
	}
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("problem %+v; want none", p)
	}
	if ev := signAudits(r); len(ev) != 0 {
		t.Fatalf("audit %+v; want none", ev)
	}
	// A connection that is not an SSO one has no sign-in to be out of.
	g.set("sbx", broker.SignIn{State: broker.SignInNotSSO})
	r.sch.CheckSignIns(context.Background())
	if _, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatal("a not-SSO connection is a problem")
	}
}

// A renewable (expired, refreshable) sign-in is renewed ahead, once per slot,
// through the injected renew func; when it works there is no problem.
func TestPreCheckRenewableRenews(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInRenewable, Until: mon7.Add(-20 * time.Hour)})
	// A renewed token lasts about 8 hours: it ends before the slot, and is
	// still not a problem, because the SDK renews it again at the run.
	g.afterOK = &broker.SignIn{State: broker.SignedIn, Until: mon7.Add(-2 * time.Hour), Refreshable: true}
	r.sch.CheckSignIns(context.Background())
	if got := g.renewals(); len(got) != 1 || got[0] != "sbx" {
		t.Fatalf("renewed %v; want [sbx]", got)
	}
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("a renewed sign-in is a problem: %+v", p)
	}
	r.sch.CheckSignIns(context.Background())
	r.sch.CheckSignIns(context.Background())
	if got := g.renewals(); len(got) != 1 {
		t.Fatalf("renewed %v; want one renew per slot", got)
	}
	if ev := signAudits(r); len(ev) != 0 {
		t.Fatalf("audit %+v; a renewable sign-in needs no row", ev)
	}
}

// A renew that fails is a problem for that slot, with the same words.
func TestPreCheckRenewFailureSetsProblem(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInRenewable, Until: mon7.Add(-20 * time.Hour)})
	g.renewErr = errors.New("invalid_grant")
	r.sch.CheckSignIns(context.Background())
	p, ok := r.sch.SignInProblem(signInID)
	if !ok || p.Text != "Sign in before Monday 07:00" {
		t.Fatalf("problem %+v ok=%v; want the sign-in problem", p, ok)
	}
	if len(signAudits(r)) != 1 {
		t.Fatalf("audit %+v; want one row", signAudits(r))
	}
}

// An expired sign-in sets the instance problem: "Sign in before Monday 07:00"
// (the slot, in the host zone), the existing sso-login fix, the connection and
// the token's expiry; one audit row per slot, however often it is checked.
func TestPreCheckExpiredSetsProblem(t *testing.T) {
	until := mon7.Add(-30 * time.Hour)
	r, g := signRig(t, broker.SignIn{State: broker.SignInExpired, Until: until})
	r.sch.CheckSignIns(context.Background())
	p, ok := r.sch.SignInProblem(signInID)
	if !ok {
		t.Fatal("no problem for an expired sign-in")
	}
	if p.Text != "Sign in before Monday 07:00" || p.Fix != FixSSOLogin || p.SignInProfile != "host-sbx" ||
		!p.Slot.Equal(mon7) || !p.Until.Equal(until) || len(p.Connections) != 1 || p.Connections[0] != "sbx" {
		t.Fatalf("problem %+v", p)
	}
	if got := g.renewals(); len(got) != 0 {
		t.Fatalf("an expired sign-in was renewed: %v", got)
	}
	r.sch.CheckSignIns(context.Background())
	ev := signAudits(r)
	if len(ev) != 1 || ev[0].Name != "p/cost" || ev[0].Kind != "app" || ev[0].Actor != "culibox" ||
		!strings.Contains(ev[0].Detail, "Sign in before Monday 07:00") {
		t.Fatalf("audit %+v; want one app_sign_in_needed row for p/cost", ev)
	}
	// Every other state that is not a usable sign-in is the same problem; a
	// sign-in that ends before the slot is too.
	for _, st := range []broker.SignIn{{State: broker.SignInNever}, {State: broker.SignInUnknown},
		{State: broker.SignInIncomplete}, {State: broker.SignInNoProfile}, signedUntil(mon7.Add(-time.Minute))} {
		g.set("sbx", st)
		if _, ok := r.sch.SignInProblem(signInID); !ok {
			t.Errorf("state %v: no problem", st)
		}
	}
}

// The problem is derived each time it is read: once the sign-in is fresh the
// same instance has none, with no clearing step.
func TestProblemClearsWhenSignedIn(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInExpired})
	r.sch.CheckSignIns(context.Background())
	if _, ok := r.sch.SignInProblem(signInID); !ok {
		t.Fatal("no problem to clear")
	}
	// A fresh `aws sso login` lasts about 8 hours: it ends before the slot, but
	// its refresh token lets the SDK renew it at the run, so the person is signed in.
	g.set("sbx", broker.SignIn{State: broker.SignedIn, Until: mon7.Add(-2 * time.Hour), Refreshable: true})
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("problem %+v after signing in", p)
	}
	// and one that lasts through the slot is fine with no refresh material.
	g.set("sbx", signedUntil(mon7.Add(2*time.Hour)))
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("problem %+v after signing in through the slot", p)
	}
}

// A sign-in that ends before the slot but can be refreshed is no problem, and
// writes no audit row; the same without refresh material is one. This is the
// usual state of a person who is active (the minter refreshed their token).
func TestSignedInRefreshableIsNotAProblem(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignedIn, Until: mon7.Add(-3 * time.Hour), Refreshable: true})
	r.sch.CheckSignIns(context.Background())
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("problem %+v for a refreshable sign-in", p)
	}
	if ev := signAudits(r); len(ev) != 0 {
		t.Fatalf("audit %+v; want none", ev)
	}
	if got := g.renewals(); len(got) != 0 {
		t.Fatalf("renewed %v; a signed-in token is not renewed ahead", got)
	}
	g.set("sbx", broker.SignIn{State: broker.SignedIn, Until: mon7.Add(-3 * time.Hour)})
	if _, ok := r.sch.SignInProblem(signInID); !ok {
		t.Fatal("a sign-in that ends before the slot with nothing to refresh it is a problem")
	}
}

// A failed renew counts only for the token it was tried on: a new sign-in (a
// different expiry) ends it, so the card does not keep a problem the person
// has already fixed. One connection's failed renew does not mark another's.
func TestRenewFailureEndsWithANewSignIn(t *testing.T) {
	r := newRig(t, "skip", mon7.Add(-10*time.Hour))
	r.addInstance(signInID, "p", mon7.Add(-6*24*time.Hour))
	u1 := mon7.Add(-20 * time.Hour)
	g := &signs{state: map[string]broker.SignIn{
		"a": {State: broker.SignInRenewable, Until: u1, Refreshable: true},
		"b": {State: broker.SignInRenewable, Until: u1, Refreshable: true},
	}, conns: []config.AWSConnection{conn("a", "host-a"), conn("b", "host-b")}}
	cfg := g.config(r)
	failA := func(_ context.Context, c config.AWSConnection) error {
		if c.Name == "a" {
			return errors.New("network down")
		}
		return nil // renewed; the cache read again still says renewable on the same token
	}
	cfg.SignInRenew = failA
	r.sch = r.newScheduler(cfg)
	r.sch.CheckSignIns(context.Background())
	p, ok := r.sch.SignInProblem(signInID)
	if !ok || len(p.Connections) != 1 || p.Connections[0] != "a" {
		t.Fatalf("problem %+v ok=%v; want a problem for connection a only (b's renew worked)", p, ok)
	}
	// Signed in again (a new token, expired again by the time it is read, so still
	// renewable but with another expiry): the failure of the old one is not held against it.
	g.set("a", broker.SignIn{State: broker.SignInRenewable, Until: u1.Add(time.Hour), Refreshable: true})
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("problem %+v after a new sign-in", p)
	}
	// And a signed-in one clears it too.
	g.set("a", broker.SignIn{State: broker.SignInRenewable, Until: u1, Refreshable: true})
	if _, ok := r.sch.SignInProblem(signInID); !ok {
		t.Fatal("the same token that failed to renew is a problem again")
	}
	g.set("a", broker.SignIn{State: broker.SignedIn, Until: mon7.Add(-1 * time.Hour), Refreshable: true})
	if p, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatalf("problem %+v after signing in", p)
	}
}

// A slot beyond the lead time is not looked at, and neither is an instance
// that is off, paused, or whose lead is turned off.
func TestPreCheckOnlyWithinLeadOfLiveInstance(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInExpired})
	r.clock.set(mon7.Add(-13 * time.Hour))
	r.sch.CheckSignIns(context.Background())
	if _, ok := r.sch.SignInProblem(signInID); ok || g.reads != 0 || len(signAudits(r)) != 0 {
		t.Fatalf("13 h ahead of a 12 h lead: reads=%d audit=%+v", g.reads, signAudits(r))
	}
	r.clock.set(mon7.Add(-11 * time.Hour))
	if _, ok := r.sch.SignInProblem(signInID); !ok {
		t.Fatal("11 h ahead: want the problem")
	}

	// off
	if err := r.st.SetEnabled(signInID, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatal("a turned off instance has a sign-in problem")
	}
	if err := r.st.SetEnabled(signInID, true); err != nil {
		t.Fatal(err)
	}
	// its gate closed (not approved): its slots run nothing, so nothing to sign in for
	r.gate = func(store.Instance) (bool, string) { return false, "closed" }
	if _, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatal("an instance whose gate is closed has a sign-in problem")
	}
	r.gate = nil
	// paused
	if _, err := r.st.SetPausedIfClear(signInID, apps.PausedNeedReconfirm, "x"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.sch.SignInProblem(signInID); ok {
		t.Fatal("a paused instance has a sign-in problem")
	}
}

func TestPreCheckLeadSettingAndOff(t *testing.T) {
	r := newRig(t, "skip", mon7.Add(-5*time.Hour))
	r.addInstance(signInID, "p", mon7.Add(-6*24*time.Hour))
	g := &signs{state: map[string]broker.SignIn{"sbx": {State: broker.SignInExpired}}, conns: []config.AWSConnection{conn("sbx", "h")}}
	cfg := g.config(r)
	cfg.SignInLead = 4 * time.Hour
	s := r.newScheduler(cfg)
	s.CheckSignIns(context.Background())
	if _, ok := s.SignInProblem(signInID); ok || g.reads != 0 {
		t.Fatal("5 h ahead of a 4 h lead was looked at")
	}
	r.clock.set(mon7.Add(-3 * time.Hour))
	if _, ok := s.SignInProblem(signInID); !ok {
		t.Fatal("3 h ahead of a 4 h lead: want the problem")
	}
	cfg.SignInLead = -1
	off := r.newScheduler(cfg)
	off.CheckSignIns(context.Background())
	if _, ok := off.SignInProblem(signInID); ok {
		t.Fatal("a negative lead still checks")
	}
}

// The renew call (a network call) runs with the scheduler's lock free: Run now
// and a tick are not held up behind it.
func TestPreCheckHoldsNoLockDuringRenew(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInRenewable})
	g.hold, g.inRenew = make(chan struct{}), make(chan struct{}, 1)
	done := make(chan struct{})
	go func() { r.sch.CheckSignIns(context.Background()); close(done) }()
	waitFor(t, g.inRenew, "the renew never started")
	locked := make(chan struct{})
	go func() {
		r.sch.mu.Lock()
		r.sch.mu.Unlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("the scheduler lock was held during the renew")
	}
	close(g.hold)
	waitFor(t, done, "the check never returned")
}

// The reads of the host's files (conns, read) are outside the lock too.
func TestPreCheckHoldsNoLockDuringRead(t *testing.T) {
	r := newRig(t, "skip", mon7.Add(-10*time.Hour))
	r.addInstance(signInID, "p", mon7.Add(-6*24*time.Hour))
	in, release := make(chan struct{}, 1), make(chan struct{})
	r.sch = r.newScheduler(Config{
		SignInConns: func(store.Instance) ([]config.AWSConnection, error) {
			return []config.AWSConnection{conn("sbx", "h")}, nil
		},
		SignInRead: func(context.Context, config.AWSConnection, time.Time) broker.SignIn {
			in <- struct{}{}
			<-release
			return broker.SignIn{State: broker.SignInExpired}
		},
	})
	done := make(chan struct{})
	go func() { r.sch.CheckSignIns(context.Background()); close(done) }()
	waitFor(t, in, "the read never started")
	locked := make(chan struct{})
	go func() {
		r.sch.mu.Lock()
		r.sch.mu.Unlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("the scheduler lock was held during the read")
	}
	close(release)
	waitFor(t, done, "the check never returned")
}

// The loop the scheduler owns runs the check without being asked.
func TestPreCheckLoopRuns(t *testing.T) {
	r, _ := signRig(t, broker.SignIn{State: broker.SignInExpired})
	r.sch.Start()
	deadline := time.Now().Add(5 * time.Second)
	for len(signAudits(r)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the scheduler's own loop never checked the sign-in")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitFor(t *testing.T, c <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
	}
}

// With no read seam the scheduler reads the host's own files, and an
// sso_direct connection is judged the stricter way (SignInOfDirect): its
// source profile must itself be an IAM Identity Center one. The same profile
// as an assume_role connection is judged by the profile it signs in with.
func TestReadSignInDefaultUsesTheDirectReadForSSODirect(t *testing.T) {
	hostSSO(t)
	r := newRig(t, "skip", mon7)
	asRole := conn("c", "role")
	direct := conn("c", "role")
	direct.Mode = config.AWSModeSSODirect
	now := time.Now()
	if st := r.sch.readSignIn(context.Background(), asRole, now); st.State != broker.SignInExpired {
		t.Fatalf("assume_role over an SSO source profile: %v; want expired (the source's sign-in)", st)
	}
	if st := r.sch.readSignIn(context.Background(), direct, now); st.State != broker.SignInNotSSO {
		t.Fatalf("sso_direct on an assume-role profile: %v; want not_sso (the direct read)", st)
	}
	// A pure SSO profile is the same either way.
	pure := conn("c", "dev")
	pure.Mode = config.AWSModeSSODirect
	if st := r.sch.readSignIn(context.Background(), pure, now); st.State != broker.SignInExpired {
		t.Fatalf("sso_direct on the SSO profile: %v; want expired", st)
	}
}

// ---- the sign-in now ----

// SignInNow looks at the sign-in as it is, however far the next slot is and
// with the look ahead of a slot turned off: what is signed out is the problem,
// with no slot. A connection it cannot tell about is left to the run, which
// says what is wrong with it.
func TestSignInNow(t *testing.T) {
	until := mon7.Add(-30 * time.Hour)
	for _, c := range []struct {
		st   broker.SignIn
		want bool
	}{
		{broker.SignIn{State: broker.SignInExpired, Until: until}, true},
		{broker.SignIn{State: broker.SignInNever}, true},
		{broker.SignIn{State: broker.SignInNotSSO}, false},
		{signedUntil(mon7.Add(-9 * time.Hour)), false}, // good now, not at the slot
		{broker.SignIn{State: broker.SignInNoProfile}, false},
		{broker.SignIn{State: broker.SignInUnknown}, false},
	} {
		r, g := signRig(t, c.st)
		cfg := g.config(r)
		cfg.SignInLead = -1
		r.sch = r.newScheduler(cfg)
		p, ok := r.sch.SignInNow(context.Background(), signInID)
		if ok != c.want {
			t.Errorf("%v: problem %+v, %v", c.st, p, ok)
			continue
		}
		if !ok {
			continue
		}
		if p.Fix != FixSSOLogin || p.SignInProfile != "host-sbx" || !p.Slot.IsZero() || !p.Until.Equal(c.st.Until) ||
			len(p.Connections) != 1 || p.Connections[0] != "sbx" || !strings.Contains(p.Text, `"sbx"`) {
			t.Errorf("%v: problem %+v", c.st, p)
		}
		if again, ok := r.sch.SignedOut(context.Background(), signInID); !ok || again.Text != p.Text {
			t.Errorf("%v: the card reads %+v, %v", c.st, again, ok)
		}
	}
}

// A renewable sign-in is renewed by the press; the card's read never renews.
// One whose renew fails is signed out for both, until the token is another one.
func TestSignInNowRenewsFirst(t *testing.T) {
	ctx := context.Background()
	old := broker.SignIn{State: broker.SignInRenewable, Until: mon7.Add(-20 * time.Hour), Refreshable: true}
	r, g := signRig(t, old)
	g.conns = append(g.conns, conn("two", "host-sbx")) // the same sign-in
	g.state["two"] = old
	if p, ok := r.sch.SignedOut(ctx, signInID); ok || len(g.renewals()) != 0 {
		t.Fatalf("a read: %+v, renewed %v", p, g.renewals())
	}
	if p, ok := r.sch.SignInNow(ctx, signInID); ok || len(g.renewals()) == 0 {
		t.Fatalf("renewed %v, problem %+v", g.renewals(), p)
	}
	g.mu.Lock()
	g.renewed, g.renewErr = nil, errors.New("invalid_grant")
	g.mu.Unlock()
	p, ok := r.sch.SignInNow(ctx, signInID)
	if !ok || len(p.Connections) != 2 {
		t.Fatalf("a renew that failed: %+v, %v", p, ok)
	}
	if got := g.renewals(); len(got) != 1 {
		t.Fatalf("one sign-in was asked for %d times: %v", len(got), got)
	}
	if _, ok := r.sch.SignedOut(ctx, signInID); !ok {
		t.Fatal("the card does not say what the press said")
	}
	for _, n := range []string{"sbx", "two"} {
		g.set(n, broker.SignIn{State: broker.SignInRenewable, Until: mon7.Add(-time.Hour), Refreshable: true})
	}
	if p, ok := r.sch.SignedOut(ctx, signInID); ok {
		t.Fatalf("after another sign-in: %+v", p)
	}
}

// Run now and Run trial start nothing while signed out: the refusal has the
// problem, is audited, and costs no run of the day. An app that may not run for
// another reason is told that reason.
func TestManualRunNeedsTheSignIn(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInExpired})
	var need *SignInNeeded
	if err := r.sch.RunNow(signInID, "web"); !errors.As(err, &need) || need.SignInProfile != "host-sbx" {
		t.Fatalf("Run now signed out: %v", err)
	}
	r.noStart()
	ev := r.audit.events()
	if len(ev) != 1 || ev[0].Action != apps.ActionRunNow || !strings.HasPrefix(ev[0].Detail, "refused: ") {
		t.Fatalf("audit %+v", ev)
	}
	if n, _ := r.sch.RunNowLeft(signInID); n != DefaultRunNowPerDay {
		t.Fatalf("%d runs left", n)
	}
	r.decide = func(store.Instance, apps.Live) (bool, string) { return false, "closed" }
	var ref *Refused
	if err := r.sch.RunNow(signInID, "web"); !errors.As(err, &ref) || ref.Reason != "closed" {
		t.Fatalf("a closed gate: %v", err)
	}
	if err := r.sch.RunTrial(signInID, "web"); !errors.As(err, &need) {
		t.Fatalf("Run trial signed out: %v", err)
	}
	r.decide = nil
	g.set("sbx", signedUntil(mon7))
	if err := r.sch.RunNow(signInID, "web"); err != nil {
		t.Fatalf("Run now signed in: %v", err)
	}
	r.waitStarted()
}

// An own role that cannot be used refuses a Run now and a Run trial before it is
// queued, in its words: it costs no run of the day, and nobody is asked to sign in
// first. A closed gate still says its own words.
func TestManualRunNeedsTheOwnRole(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInExpired})
	why := "the file does not cover this app"
	r.sch.cfg.OwnRole = func(app string, p permission.Power) string {
		if app != r.app.Name || len(p.Hosts) != 1 || p.Hosts[0] != "of the record" {
			t.Errorf("asked about %q, %+v", app, p)
		}
		return why
	}
	r.live = func(store.Instance) apps.Live {
		return apps.Live{Request: &permission.Request{State: permission.Trial, Power: permission.Power{Hosts: []string{"of the record"}}}}
	}
	refused := func(run func(string, string) error, want string) {
		t.Helper()
		var ref *Refused
		if err := run(signInID, "web"); !errors.As(err, &ref) || ref.Reason != want {
			t.Fatalf("%v, want %q", err, want)
		}
	}
	refused(r.sch.RunNow, why)
	r.decide = func(store.Instance, apps.Live) (bool, string) { return false, "closed" }
	refused(r.sch.RunTrial, why)
	refused(r.sch.RunNow, "closed")
	r.decide = nil
	r.noStart()
	if ev := r.audit.events(); len(ev) != 3 || ev[1].Action != apps.ActionRunTrial || ev[1].Detail != "refused: "+why {
		t.Errorf("audit %+v", ev)
	}
	if n, _ := r.sch.RunNowLeft(signInID); n != DefaultRunNowPerDay {
		t.Errorf("%d runs left", n)
	}
	g.set("sbx", signedUntil(mon7))
	asked, role := 0, r.sch.cfg.OwnRole
	r.sch.cfg.OwnRole = func(app string, p permission.Power) string { // turned off during the look at the sign-in
		if asked++; asked == 1 {
			return ""
		}
		return role(app, p)
	}
	refused(r.sch.RunNow, why)
	r.noStart()
	why = ""
	if err := r.sch.RunNow(signInID, "web"); err != nil {
		t.Fatal(err)
	}
	r.waitStarted()
}

// AWS is asked for a new sign-in only for a run that may start, and what may
// start is judged again after it: a renew can take half a minute.
func TestManualRunIsJudgedBeforeAndAfterTheRenew(t *testing.T) {
	old := broker.SignIn{State: broker.SignInRenewable, Until: mon7.Add(-20 * time.Hour), Refreshable: true}
	// The gate's words are the live half's Hold, so a stale read shows.
	decide := func(_ store.Instance, lv apps.Live) (bool, string) { return lv.Hold == "", lv.Hold }
	refused := func(t *testing.T, r *rig, want string) {
		t.Helper()
		var ref *Refused
		if err := r.sch.RunNow(signInID, "web"); !errors.As(err, &ref) || ref.Reason != want {
			t.Fatalf("%v; want refused with %q", err, want)
		}
		r.noStart()
		if ev := r.audit.events(); len(ev) != 1 || ev[0].Detail != "refused: "+want {
			t.Fatalf("audit %+v", ev)
		}
	}
	t.Run("ended", func(t *testing.T) {
		r, g := signRig(t, old)
		r.decide, r.live = decide, func(store.Instance) apps.Live { return apps.Live{Hold: "ended"} }
		refused(t, r, "ended")
		if got := g.renewals(); len(got) != 0 {
			t.Fatalf("renewed %v for a run that is refused", got)
		}
	})
	t.Run("ends during the renew", func(t *testing.T) {
		r, g := signRig(t, old)
		r.decide, r.live = decide, func(store.Instance) apps.Live {
			if len(g.renewals()) > 0 {
				return apps.Live{Hold: "ended"}
			}
			return apps.Live{}
		}
		refused(t, r, "ended")
		if got := g.renewals(); len(got) != 1 {
			t.Fatalf("renewed %v", got)
		}
	})
	t.Run("turned off during the renew", func(t *testing.T) {
		r, g := signRig(t, old)
		g.hold, g.inRenew = make(chan struct{}), make(chan struct{}, 1)
		go func() {
			<-g.inRenew
			r.st.SetEnabled(signInID, false) //nolint:errcheck // the refusal shows it
			close(g.hold)
		}()
		refused(t, r, "this app is turned off in this project")
	})
}

// Of two presses at once one renews the token and the other is refused by AWS,
// for a token that was used. It is signed in all the same.
func TestSignInNowAfterAnotherRenewWon(t *testing.T) {
	r, g := signRig(t, broker.SignIn{State: broker.SignInRenewable, Until: mon7.Add(-20 * time.Hour), Refreshable: true})
	g.hold, g.inRenew = make(chan struct{}), make(chan struct{}, 1)
	g.renewErr = errors.New("invalid_grant")
	go func() {
		<-g.inRenew
		g.set("sbx", signedUntil(mon7)) // the other press's
		close(g.hold)
	}()
	if p, ok := r.sch.SignInNow(context.Background(), signInID); ok {
		t.Fatalf("problem %+v", p)
	}
	if p, ok := r.sch.SignedOut(context.Background(), signInID); ok {
		t.Fatalf("the card: %+v", p)
	}
}
