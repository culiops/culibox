package runner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/unattended"
)

const ownTestRole = "arn:aws:iam::123456789012:role/agentbox-app-fixture-0a0a0a0a-01020304"

// roleFor is an approval that names the app's own role for some connections.
type roleFor struct {
	allowAll
	roles map[string]*broker.UnattendedRole
	err   error
}

func (a roleFor) AppRole(_, connection string) (*broker.UnattendedRole, error) {
	if r := a.roles[connection]; r != nil || a.err == nil {
		return r, nil
	}
	return nil, a.err
}

type mintLog struct{ ins []broker.MintInput }

func (m *mintLog) Mint(_ context.Context, in broker.MintInput) (broker.Creds, error) {
	m.ins = append(m.ins, in)
	return broker.Creds{AccessKeyID: "ASIATEST", SecretAccessKey: "s", SessionToken: "t", Expiration: time.Now().Add(15 * time.Minute),
		Principal: ownTestRole, SessionName: "0a"}, nil
}

// Nobody has to be signed in to a connection whose approval names the app's own role;
// the others of the step are looked at as ever. A role that cannot be used stops the
// step before its box, in the approval's words, also when the person is signed in.
func TestStepAccessOfAnOwnRole(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "ow")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	conn := func(name string) config.AWSConnection {
		return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: "p-" + name, RoleARN: testRole, Region: "us-east-1"}}
	}
	own := map[string]*broker.UnattendedRole{"main": {Setup: "0a0a0a0a", Connection: "main", RoleARN: ownTestRole, Region: "us-east-1", App: "fixture"}}
	both := []StepAWS{demoAWS[0], {Connection: "other", Actions: demoAWS[0].Actions, Narrowed: true, AccountID: demoAWS[0].AccountID}}
	broken := errors.Join(unattended.ErrBroken, errors.New("the trust policy changed"))
	for name, tc := range map[string]struct {
		aws       []StepAWS
		ap        roleFor
		signedOut bool
		wantOut   string // the connection to sign in to
		wantErr   error
		looked    int
	}{
		"its only connection, signed out":  {aws: demoAWS, ap: roleFor{roles: own}, signedOut: true},
		"another one too, signed out":      {aws: both, ap: roleFor{roles: own}, signedOut: true, wantOut: "other", looked: 1},
		"another one too, signed in":       {aws: both, ap: roleFor{roles: own}, looked: 1},
		"none, signed out":                 {aws: demoAWS, signedOut: true, wantOut: "main", looked: 1},
		"it cannot be used, signed out":    {aws: demoAWS, ap: roleFor{err: &broker.AppRoleError{Connection: "main", Err: broken}}, signedOut: true, wantErr: unattended.ErrBroken},
		"it cannot be used, and signed in": {aws: demoAWS, ap: roleFor{err: &broker.AppRoleError{Connection: "main", Err: broken}}, wantErr: unattended.ErrBroken},
		"it cannot be read":                {aws: demoAWS, ap: roleFor{err: errors.New("disk")}, wantErr: errors.New("")},
	} {
		t.Run(name, func(t *testing.T) {
			m := &mintLog{}
			b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, m, nopRec{})
			b.SetApprovals(tc.ap)
			b.SetBoxSource(anyBox{})
			sb := NewServiceBroker(broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}},
				func(string) ([]config.AWSConnection, error) {
					return []config.AWSConnection{conn("main"), conn("other")}, nil
				}, false).(*serviceBroker)
			looked := 0
			sb.signIn = func(context.Context, config.AWSConnection, time.Time) broker.SignIn {
				looked++
				if tc.signedOut {
					return broker.SignIn{State: broker.SignInExpired}
				}
				return broker.SignIn{State: broker.SignInRenewable, Until: time.Now().Add(time.Hour)}
			}
			g := BrokerGrant{ID: "step-cdef0123456789ab", Box: "ab-step-cdef0123456789ab", Instance: testInst, Project: "demo", AWS: tc.aws, TTL: time.Minute,
				Approval: broker.StepApproval{RequestID: "q", NeedsHash: "h"}}
			ba, err := sb.StepAccess(g)
			if looked != tc.looked {
				t.Errorf("%d sign-ins looked at, want %d", looked, tc.looked)
			}
			var out *SignedOutError
			var no *ApprovalError
			switch {
			case tc.wantOut != "":
				if !errors.As(err, &out) || out.Connection != tc.wantOut {
					t.Fatalf("%v; want signed out of %q", err, tc.wantOut)
				}
				return
			case tc.wantErr != nil:
				if !errors.As(err, &no) || no.Reason == "" || len(ba.Env) != 0 {
					t.Fatalf("%+v, %v; want refused in words", ba, err)
				}
				if errors.Is(tc.wantErr, unattended.ErrBroken) && (!errors.Is(err, unattended.ErrBroken) || !strings.Contains(no.Reason, "Press Fix or Turn off")) {
					t.Errorf("%q, %v", no.Reason, err)
				}
				return
			case err != nil:
				t.Fatal(err)
			}
			defer sb.EndStep(g.ID)
			tok, _ := envValue(ba.Env, broker.TokenEnv)
			for _, a := range tc.aws {
				req := httptest.NewRequest(http.MethodPost, "/v1/credentials", strings.NewReader(`{"name":"`+a.Connection+`"}`))
				req.RemoteAddr = "100.64.0.9:4000"
				req.Header.Set("Authorization", "Bearer "+tok)
				w := httptest.NewRecorder()
				b.Handler().ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("%s: %d: %s", a.Connection, w.Code, w.Body)
				}
				in := m.ins[len(m.ins)-1]
				if isOwn := in.Unattended != nil; isOwn != (a.Connection == "main") || isOwn && (*in.Unattended != *own["main"] || in.SourceProfile != "") {
					t.Errorf("%s: mint %+v", a.Connection, in)
				}
			}
		})
	}
}
