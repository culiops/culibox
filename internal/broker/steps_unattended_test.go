package broker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// An app step whose approval names a role made for the app: its credential comes
// from that role alone. What holds on every kind of connection (the three
// checks, the audit row before the credential leaves, the cache) is in
// steps_test.go, where the app's own role is one of the kinds.

const (
	ownRoleARN = "arn:aws:iam::111111111111:role/agentbox-app-fixture-0a0a0a0a-01020304"
	ownSerial  = "4a0b0c0d0e0f00112233445566778899"
)

func ownRole() *UnattendedRole {
	return &UnattendedRole{Setup: "0a0a0a0a", Connection: "a", RoleARN: ownRoleARN, Region: "ap-southeast-1", App: "fixture",
		AnchorARN:  "arn:aws:rolesanywhere:ap-southeast-1:111111111111:trust-anchor/00000000-0000-4000-8000-000000000001",
		ProfileARN: "arn:aws:rolesanywhere:ap-southeast-1:111111111111:profile/00000000-0000-4000-8000-000000000001"}
}

func newOwnRoleStep(t *testing.T) (*appStep, StepGrant) {
	t.Helper()
	b, fm, rec, now := setup(t, nil)
	s := &appStep{b: b, fm: fm, rec: rec, now: now, ap: &fakeApprovals{}, sc: StepConn{Conn: connA(), Actions: stepActions, Unattended: ownRole()}}
	b.SetApprovals(s.ap)
	return s, stepGrant(s.sc)
}

// The mint names the role and nothing of the person's sign-in, and the row says
// who the credential is, the way, and the certificate.
func TestUnattendedStepMint(t *testing.T) {
	s, g := newOwnRoleStep(t)
	key := s.b.SourceKeyOf(connA().SourceProfile)
	s.b.ssoBad[key] = *s.now // another session waits for the person's sign-in
	tok := addStep(t, s.b, g)
	if w := s.call(tok); w.Code != 200 || !strings.Contains(w.Body.String(), "ASIAFAKE") || strings.Contains(w.Body.String(), ownRoleARN) {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	in := s.fm.calls[0]
	if in.Unattended == nil || *in.Unattended != *ownRole() {
		t.Fatalf("mint for %+v", in.Unattended)
	}
	if in.Unattended = nil; in != (MintInput{Region: "ap-southeast-1", Duration: credTTL}) {
		t.Errorf("the mint names more than the app's own role: %+v", in)
	}
	r := lastRow(s.rec)
	if r.Outcome != OutcomeMinted || r.RoleARN != ownRoleARN || r.AccountID != "111111111111" || r.Mode != ModeUnattended || r.SourceIdentity != ownSerial ||
		r.Narrowed != permission.PremadeRole || r.Request != stepReq || r.Entry != "a" || !r.Expires.Equal(s.now.Add(credTTL)) {
		t.Errorf("row %+v", r)
	}
	if _, bad := s.b.ssoBad[key]; !bad {
		t.Error("the app's own role says nothing about the person's sign-in, and its flag is gone")
	}
	if s.b.StepNotLimited(stepID) {
		t.Error("it counts as not limited")
	}
}

// What the box is told is the end on this computer's clock, at most 15 minutes
// away and never after the end of the approval, cached or not. The row has the end that
// AWS holds the credential to.
func TestUnattendedCredentialEnds(t *testing.T) {
	for name, tc := range map[string]struct{ session, approval, want, row time.Duration }{
		"the session's own":           {14 * time.Minute, 0, 14 * time.Minute, 14 * time.Minute},
		"a session longer than asked": {16 * time.Minute, time.Hour, credTTL, 16 * time.Minute},
		"the approval ends first":     {credTTL, 10 * time.Minute, 10 * time.Minute, credTTL},
	} {
		t.Run(name, func(t *testing.T) {
			s, g := newOwnRoleStep(t)
			s.fm.exp = func(MintInput) time.Time { return s.now.Add(tc.session) }
			if tc.approval > 0 {
				g.Approval.Ends = s.now.Add(tc.approval)
			}
			tok, want := addStep(t, s.b, g), s.now.Add(tc.want)
			for i := range 2 {
				var got struct{ Expiration time.Time }
				w := s.call(tok)
				decode(t, w, &got)
				if w.Code != 200 || !got.Expiration.Equal(want.Truncate(time.Second)) {
					t.Errorf("answer %d ends at %v, want %v", i, got.Expiration, want)
				}
			}
			if r := lastRow(s.rec); s.fm.callCount() != 1 || !r.Expires.Equal(s.now.Add(tc.row)) {
				t.Errorf("%d mints, the row ends at %v, want %v", s.fm.callCount(), r.Expires, s.now.Add(tc.row))
			}
		})
	}
}

// The end that is kept in the cache is a time of day, also when it was cut to 15
// minutes by a clock with a monotonic reading: awake time alone would hand out a dead
// credential after a sleep.
func TestOwnRoleEndCountsSleep(t *testing.T) {
	now := time.Now()
	c := Creds{Principal: ownRoleARN, SessionName: ownSerial, Expiration: now.Add(16 * time.Minute)}
	if err := checkOwnRole(&c, *ownRole(), now); err != nil || c.Expiration != c.Expiration.Round(0) || c.Expiration.After(now.Add(credTTL)) {
		t.Errorf("%v, the end is %v", err, c.Expiration)
	}
}

// The credential is judged by who AWS says it is, and not by who was asked for.
func TestUnattendedWrongAnswer(t *testing.T) {
	for name, edit := range map[string]func(c *Creds, now time.Time){
		"another role":     func(c *Creds, _ time.Time) { c.Principal = connRoleA },
		"another account":  func(c *Creds, _ time.Time) { c.Principal = strings.Replace(ownRoleARN, "1111", "2222", 1) },
		"no role":          func(c *Creds, _ time.Time) { c.Principal = "" },
		"it has ended":     func(c *Creds, now time.Time) { c.Expiration = now },
		"it has no end":    func(c *Creds, _ time.Time) { c.Expiration = time.Time{} },
		"no serial number": func(c *Creds, _ time.Time) { c.SessionName = "" },
	} {
		t.Run(name, func(t *testing.T) {
			s, g := newOwnRoleStep(t)
			s.ap.power = &permission.Power{Targets: []permission.Target{{Provider: permission.ProviderAWS, Connection: "a", Account: "111111111111",
				Identity: ownRoleARN, NarrowedBy: permission.PremadeRole, Actions: stepActions}}}
			s.b.minter = answerMinter(func(MintInput) (Creds, error) {
				c := Creds{AccessKeyID: "ASIAFAKE", SecretAccessKey: "s", SessionToken: "t", Expiration: s.now.Add(credTTL), Principal: ownRoleARN, SessionName: ownSerial}
				edit(&c, *s.now)
				return c, nil
			})
			w := s.call(addStep(t, s.b, g))
			if w.Code == 200 || strings.Contains(w.Body.String(), "ASIAFAKE") || s.isCached() {
				t.Errorf("status %d: %s, cached %v", w.Code, w.Body, s.isCached())
			}
			for _, r := range s.rec.snapshot() {
				if r.Outcome == OutcomeMinted {
					t.Errorf("row %+v", r)
				}
			}
			var why *AppRoleError // refused for what it is, before the approval is asked again
			if err := s.b.StepRefused(stepID); !errors.As(err, &why) {
				t.Errorf("the run is told %v", err)
			}
		})
	}
}

type answerMinter func(MintInput) (Creds, error)

func (f answerMinter) Mint(_ context.Context, in MintInput) (Creds, error) { return f(in) }

// A certificate sign-in that fails is told to the run, by what it was, until one
// works. The box gets no word of the reason, and nobody is asked to sign in.
func TestUnattendedMintFails(t *testing.T) {
	s, g := newOwnRoleStep(t)
	tok := addStep(t, s.b, g)
	for _, cause := range []error{unattended.ErrRefused, unattended.ErrClock, unattended.ErrNoKey, ErrSSOExpired} {
		s.fm.err = &MintError{Code: "AppRole", Detail: "AccessDenied: a reason", cause: cause}
		w := s.call(tok)
		if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "a reason") || strings.Contains(w.Body.String(), "sign in") {
			t.Errorf("%v: status %d: %s", cause, w.Code, w.Body)
		}
		if r := lastRow(s.rec); r.Outcome != OutcomeSTSError || !strings.Contains(r.Error, "a reason") || r.Mode != ModeUnattended || r.RoleARN != ownRoleARN {
			t.Errorf("%v: row %+v", cause, r)
		}
		var why *AppRoleError
		if err := s.b.StepRefused(stepID); !errors.As(err, &why) || why.Connection != "a" || !errors.Is(err, cause) {
			t.Errorf("%v: the run is told %v", cause, err)
		}
	}
	if len(s.b.SSOExpiredConns(stepID)) != 0 {
		t.Error("the step waits for a sign-in")
	}
	s.fm.err = nil
	if w := s.call(tok); w.Code != 200 || s.b.StepRefused(stepID) != nil {
		t.Errorf("status %d, and the run is told %v", w.Code, s.b.StepRefused(stepID))
	}
}

// How the step was let start and what its record says are the same way, or it
// gets nothing: neither stands in for the other.
func TestNoFallbackInTheBroker(t *testing.T) {
	s, g := newOwnRoleStep(t)
	base, own := s.b, permission.Target{Provider: permission.ProviderAWS, Connection: "a", Account: "111111111111", Actions: stepActions}
	perTask := own
	own.Identity, own.NarrowedBy = ownRoleARN, permission.PremadeRole
	perTask.Identity, perTask.NarrowedBy = connRoleA, permission.PerTask
	person := g
	person.Conns = []StepConn{{Conn: connA(), Actions: stepActions}}
	for name, tc := range map[string]struct {
		grant  StepGrant
		record permission.Target
	}{
		"the record names a role, the step has the person's sign-in": {person, own},
		"the step has a role, the record names the person's sign-in": {g, perTask},
	} {
		s.ap.power = &permission.Power{Targets: []permission.Target{tc.record}}
		refusedPlainly(t, s.call(addStep(t, base, tc.grant)))
		if !errors.Is(base.StepRefused(stepID), permission.ErrOtherPower) || s.fm.callCount() != 0 {
			t.Errorf("%s: %v, %d mints", name, base.StepRefused(stepID), s.fm.callCount())
		}
		base.RemoveStep(stepID)
	}
}

// A role that cannot be used any more is a no of the approval: the run is told.
func TestAppRoleErrorIsARefusal(t *testing.T) {
	s, g := newOwnRoleStep(t)
	tok := addStep(t, s.b, g)
	why := &AppRoleError{Connection: "a", Err: unattended.ErrBroken}
	if w := s.call(tok); w.Code != 200 {
		t.Fatal(w.Body)
	}
	s.ap.refuse = func(int) error { return why }
	refusedPlainly(t, s.call(tok)) // the cached one too
	if r := lastRow(s.rec); r.Outcome != OutcomeDeniedApproval || !strings.Contains(r.Error, unattended.ErrBroken.Error()) {
		t.Errorf("row %+v", r)
	}
	if err := s.b.StepRefused(stepID); !errors.Is(err, unattended.ErrBroken) {
		t.Errorf("the run is told %v", err)
	}
}

// Of two connections that got nothing, the run is told of the app's own role when what
// is wrong with it stays, and not of the other one's hiccup; and the other way round.
// It does not matter which is the first by name.
func TestTheLastingCauseIsToldOfAnOwnRole(t *testing.T) {
	hiccup := &NarrowingError{Connection: "x", Code: "Timeout"}
	lost := &NarrowingError{Connection: "x", Code: "AccessDenied", Lost: true}
	for name, tc := range map[string]struct {
		err   error
		stays bool
	}{
		"AWS refused it":           {fmt.Errorf("%w: AccessDenied: a reason", unattended.ErrRefused), true},
		"refused, in a mint error": {&MintError{Code: "AppRole", cause: unattended.ErrRefused}, true},
		"no key":                   {unattended.ErrNoKey, true},
		"broken":                   {fmt.Errorf("%w: the connection was removed", unattended.ErrBroken), true},
		"the setup is gone":        {unattended.ErrLost, true},
		"not covered":              {fmt.Errorf("%w: apply the current file", unattended.ErrNotCovered), true},
		"off":                      {unattended.ErrOff, true},
		"half turned off":          {unattended.ErrStopping, true},
		"the clock is wrong":       {fmt.Errorf("%w: it is 9 minutes ahead of AWS", unattended.ErrClock), true},
		"being turned on":          {unattended.ErrTurningOn, false},
		"no network":               {fmt.Errorf("reach IAM Roles Anywhere in eu-west-1: %w", context.DeadlineExceeded), false},
		"AWS is in trouble":        {errors.New("IAM Roles Anywhere answered with HTTP 503"), false},
	} {
		own := &AppRoleError{Connection: "y", Err: tc.err}
		var other, want error = lost, lost
		if tc.stays {
			other, want = hiccup, own
		}
		for _, first := range []bool{true, false} {
			b, _ := answers(t)
			sp := b.stepOf(stepID)
			one, two := "a", "b"
			if !first {
				one, two = two, one
			}
			b.noteUnnarrowed(sp, one, own)
			b.noteUnnarrowed(sp, two, other)
			if err := b.StepRefused(stepID); err != want {
				t.Errorf("%s, own role first %v: told %v, want %v", name, first, err, want)
			}
		}
	}
}

// A grant with a role that is not this connection's is refused.
func TestAddStepRefusesABadAppRole(t *testing.T) {
	s, _ := newOwnRoleStep(t)
	sso := config.AWSConnection{Name: "a", AWSBinding: *ssoDirectBinding()}
	for name, edit := range map[string]func(c *StepConn){
		"sso_direct":         func(c *StepConn) { c.Conn = sso },
		"another connection": func(c *StepConn) { c.Unattended.Connection = "b" },
		"another account":    func(c *StepConn) { c.Unattended.RoleARN = strings.Replace(ownRoleARN, "1111", "2222", 1) },
		"no role":            func(c *StepConn) { c.Unattended.RoleARN = "" },
	} {
		sc := StepConn{Conn: connA(), Actions: stepActions, Unattended: ownRole()}
		edit(&sc)
		if tok, err := s.b.AddStep(stepGrant(sc)); err == nil || tok != "" {
			t.Errorf("%s: %q, %v", name, tok, err)
			s.b.RemoveStep(stepID)
		}
	}
	// The grant is the broker's own copy.
	sc := StepConn{Conn: connA(), Actions: stepActions, Unattended: ownRole()}
	tok := addStep(t, s.b, stepGrant(sc))
	sc.Unattended.RoleARN = connRoleA
	if w := s.call(tok); w.Code != 200 || s.fm.calls[0].Unattended.RoleARN != ownRoleARN {
		t.Errorf("status %d, %+v", w.Code, s.fm.calls)
	}
}

type roleApprovals struct {
	fakeApprovals
	role *UnattendedRole
	err  error
	hang chan struct{}
}

func (f *roleApprovals) AppRole(request, connection string) (*UnattendedRole, error) {
	if f.hang != nil {
		<-f.hang
	}
	if request != stepReq || connection != "a" {
		return nil, errors.New("another question")
	}
	return f.role, f.err
}

// Before a step starts, the runner asks which role it signs in with. No answer in
// time is a refusal, and never the person's sign-in.
func TestHooksAppRole(t *testing.T) {
	b, _, _, _ := setup(t, nil)
	h := Hooks{B: b, StateRoot: filepath.Join(t.TempDir(), "s")}
	b.SetApprovals(nil)
	if _, err := h.AppRole(stepID, stepReq, "a"); err == nil {
		t.Error("nothing to ask, and no error")
	}
	b.SetApprovals(&roleApprovals{role: ownRole()})
	if r, err := h.AppRole(stepID, stepReq, "a"); err != nil || *r != *ownRole() {
		t.Errorf("%+v, %v", r, err)
	}
	b.SetApprovals(&roleApprovals{err: unattended.ErrOff})
	if _, err := h.AppRole(stepID, stepReq, "a"); !errors.Is(err, unattended.ErrOff) {
		t.Error(err)
	}
	never := make(chan struct{})
	defer close(never)
	b.approvalTimeout = 10 * time.Millisecond
	b.SetApprovals(&roleApprovals{hang: never})
	if _, err := h.AppRole(stepID, stepReq, "a"); err == nil {
		t.Error("no answer, and no error")
	}
}
