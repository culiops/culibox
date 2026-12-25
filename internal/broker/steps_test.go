package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/proxyline"
)

// An app code step's broker principal (apps D15, D4): the step box mints only
// for the connection(s) its sources resolved to, with the allow-list session
// policy of its declared actions (D3); an agent step has none and never mints.

const (
	stepHex  = "cdef0123456789ab"
	stepID   = "step-" + stepHex
	stepBox  = "ab-step-" + stepHex
	stepInst = "0011223344556677"
)

var stepActions = []string{"ce:GetCostAndUsage", "ce:GetTags"}

// stepReq is the permission request the test steps run under.
const stepReq = "00112233445566778899aabbccddeeff"

func stepGrant(conns ...StepConn) StepGrant {
	return StepGrant{ID: stepID, Box: stepBox, Instance: stepInst, Conns: conns, TTL: 15 * time.Minute,
		Approval: StepApproval{RequestID: stepReq, NeedsHash: strings.Repeat("ab", 32)}}
}

// approvalAsk is one Check the broker made.
type approvalAsk struct {
	a   StepApproval
	t   permission.Target
	now time.Time
}

// fakeApprovals is one record. With no power it allows every target that says
// all it must; refuse, when set, is asked first with the number of the call.
type fakeApprovals struct {
	mu     sync.Mutex
	power  *permission.Power
	refuse func(call int) error
	hook   func() // runs inside Check, without mu held
	asks   []approvalAsk

	narrowed    int // calls of Narrowed
	narrowedErr error
}

func (f *fakeApprovals) Check(a StepApproval, t permission.Target, now time.Time) error {
	if f.hook != nil {
		f.hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, approvalAsk{a, t, now})
	if f.refuse != nil {
		if err := f.refuse(len(f.asks)); err != nil {
			return err
		}
	}
	p := permission.Power{Targets: []permission.Target{t}}
	if f.power != nil {
		p = *f.power
	}
	if ok, why := p.CoversTarget(t); !ok {
		return fmt.Errorf("%w: %s", permission.ErrOtherPower, why)
	}
	return nil
}

// Narrowing is that of the power; with none, not narrowed.
func (f *fakeApprovals) Narrowing(_, connection string) (permission.Narrowing, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.power == nil {
		return permission.NotNarrowed, nil
	}
	for _, t := range f.power.Targets {
		if t.Connection == connection {
			return t.NarrowedBy, nil
		}
	}
	return "", permission.ErrOtherPower
}

// AppRole is the role the test gave the grant: the broker is not to ask for it.
func (f *fakeApprovals) AppRole(string, string) (*UnattendedRole, error) {
	return nil, errors.New("not asked in this test")
}

// Narrowed makes the power per_task, as the record does, and then fails with
// narrowedErr when that is set.
func (f *fakeApprovals) Narrowed(_, connection string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.narrowed++
	f.setNarrowingLocked(connection, permission.PerTask)
	return f.narrowedErr
}

func (f *fakeApprovals) setNarrowingLocked(connection string, n permission.Narrowing) {
	if f.power == nil {
		return
	}
	for i := range f.power.Targets {
		if f.power.Targets[i].Connection == connection {
			f.power.Targets[i].NarrowedBy = n
		}
	}
}

// asked is a copy of the checks made so far.
func (f *fakeApprovals) asked() []approvalAsk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asks)
}

// addStep registers g and returns its token.
func addStep(t *testing.T, b *Broker, g StepGrant) string {
	t.Helper()
	tok, err := b.AddStep(g)
	if err != nil {
		t.Fatalf("AddStep: %v", err)
	}
	return tok
}

// callFrom posts to path with tok and body, arriving on box's own socket.
func callFrom(b *Broker, path, boxName, tok, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r = r.WithContext(withBox(r.Context(), boxName))
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	b.Handler().ServeHTTP(w, r)
	return w
}

func stepCall(b *Broker, tok, conn string) *httptest.ResponseRecorder {
	return callFrom(b, "/v1/credentials", stepBox, tok, `{"name":"`+conn+`"}`)
}

func TestStepMintUsesAllowList(t *testing.T) {
	b, fm, rec, _ := setup(t, nil)
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	w := stepCall(b, tok, "a")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ASIAFAKE") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	want, err := awsscope.AllowListPolicy("aws", stepActions, connA().S3Read)
	if err != nil {
		t.Fatal(err)
	}
	if fm.callCount() != 1 {
		t.Fatalf("%d mints, want 1", fm.callCount())
	}
	in := fm.calls[0]
	if in.Policy != want {
		t.Fatalf("policy = %s\nwant the allow-list policy %s", in.Policy, want)
	}
	// The base role only: a step never elevates, though connA has a write role.
	if in.SessionName != "agentbox-step-"+stepHex || in.RoleARN != connRoleA || in.SourceProfile != "prof-a" ||
		in.Region != "ap-southeast-1" || in.Duration != credTTL || in.Mode != "" {
		t.Fatalf("mint input %+v", in)
	}
	r := lastRow(rec)
	if r.Outcome != OutcomeMinted || r.SourceIdentity != "agentbox-step-"+stepHex || r.RoleARN != connRoleA || r.Elevated {
		t.Fatalf("minted row %+v", r)
	}
	// A still-valid credential is served from the cache.
	if w := stepCall(b, tok, "a"); w.Code != 200 || fm.callCount() != 1 {
		t.Fatalf("second call: status %d, %d mints", w.Code, fm.callCount())
	}
}

func TestStepMintSSODirectNoPolicy(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	g := &fakeGate{results: []awsprobe.GateResult{readOnly()}}
	b.SetGate(g.fn)
	sso := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
	tok := addStep(t, b, stepGrant(StepConn{Conn: sso, Actions: stepActions}))
	w := stepCall(b, tok, "ro")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ASIAFAKE") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if fm.callCount() != 1 || fm.calls[0].Policy != "" || fm.calls[0].Mode != config.AWSModeSSODirect {
		t.Fatalf("mint input %+v, want sso_direct with no policy", fm.calls)
	}
	if g.callCount() != 1 {
		t.Fatalf("the read-only gate ran %d times, want 1 (every sso_direct mint is gated)", g.callCount())
	}
	r := lastRow(rec)
	if r.Outcome != OutcomeMinted || r.Mode != config.AWSModeSSODirect || r.SessionID != stepID ||
		r.Profile != "app:"+stepInst || r.Entry != "ro" {
		t.Fatalf("minted row %+v", r)
	}
}

func TestStepPrincipalOnlyItsConnection(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"claude-3": liveConns()})
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))

	// Another connection of the same project, or none, is refused.
	for _, name := range []string{"b", "", "nope", "../a"} {
		if w := stepCall(b, tok, name); w.Code != http.StatusForbidden {
			t.Errorf("connection %q: status %d: %s", name, w.Code, w.Body)
		}
	}
	// Presented from any other box (a session box, another step box): refused.
	for _, other := range []string{testBox, "ab-step-0000000000000000"} {
		if w := callFrom(b, "/v1/credentials", other, tok, `{"name":"a"}`); w.Code != http.StatusForbidden {
			t.Errorf("from %s: status %d: %s", other, w.Code, w.Body)
		}
	}
	// A step token is good for AWS only: every other route refuses it.
	for _, path := range []string{"/v1/github/token", "/v1/static/token", "/v1/aws/window", "/v1/mcp/x"} {
		if w := callFrom(b, path, stepBox, tok, `{"name":"a"}`); w.Code < 400 {
			t.Errorf("%s: status %d: %s", path, w.Code, w.Body)
		}
	}
	// A token for the same id with another nonce (not the one AddStep gave) is refused.
	if w := stepCall(b, Token(secret, stepID, nonceB), "a"); w.Code != http.StatusForbidden {
		t.Errorf("foreign nonce: status %d", w.Code)
	}
	// The session's own token from its box still works, and never reaches the step's grant.
	if w := callBody(b, tokA("claude-3"), `{"name":"b"}`); w.Code != 200 {
		t.Fatalf("the session's own mint: %d %s", w.Code, w.Body)
	}
	if fm.callCount() != 1 || fm.calls[0].RoleARN != connRoleB {
		t.Fatalf("mints %+v, want only the session's", fm.calls)
	}
	for _, r := range rec.snapshot() {
		if r.SessionID == stepID && r.Outcome == OutcomeMinted {
			t.Fatalf("a refused step request minted: %+v", r)
		}
	}
	// Its own connection still mints.
	if w := stepCall(b, tok, "a"); w.Code != 200 {
		t.Fatalf("own connection: %d %s", w.Code, w.Body)
	}
}

func TestStepMintAudited(t *testing.T) {
	b, _, rec, _ := setup(t, nil)
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	if w := stepCall(b, tok, "a"); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	r := lastRow(rec)
	if r.Outcome != OutcomeMinted || r.SessionID != stepID || r.Profile != "app:"+stepInst ||
		r.AccountID != "111111111111" || r.SourceIdentity != "agentbox-step-"+stepHex || r.Entry != "a" ||
		r.ScopeHash != connA().DefHash() || r.Tier != TierBox || r.Expires.IsZero() {
		t.Fatalf("minted row %+v", r)
	}
	// A refusal is audited with the same actor.
	if w := stepCall(b, tok, "b"); w.Code != http.StatusForbidden {
		t.Fatalf("other connection: %d", w.Code)
	}
	if r := lastRow(rec); r.Outcome != OutcomeDeniedScope || r.SessionID != stepID || r.Profile != "app:"+stepInst || r.Tier != TierBox {
		t.Fatalf("refusal row %+v", r)
	}
	// A credential that cannot be audited is not handed out, and not cached.
	b.mu.Lock()
	delete(b.cache, connKey{stepID, "a"}) // the next request mints (Forget leaves a live step alone)
	b.mu.Unlock()
	rec.mu.Lock()
	rec.recErr = errors.New("disk full")
	rec.mu.Unlock()
	if w := stepCall(b, tok, "a"); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "ASIA") {
		t.Fatalf("unaudited: status %d: %s", w.Code, w.Body)
	}
	b.mu.Lock()
	_, cachedIt := b.cache[connKey{stepID, "a"}]
	b.mu.Unlock()
	if cachedIt {
		t.Fatal("an unaudited credential was cached")
	}
}

func TestAgentStepCannotMint(t *testing.T) {
	b, fm, rec, now := setup(t, nil)
	// No principal: an agent step has none, so even a well-formed step token is refused.
	if w := stepCall(b, Token(secret, stepID, nonceA), "a"); w.Code != http.StatusForbidden {
		t.Fatalf("no principal: status %d: %s", w.Code, w.Body)
	}
	// A principal that was removed, or has expired, is the same as none.
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	if w := stepCall(b, tok, "a"); w.Code != 200 {
		t.Fatalf("live principal: %d %s", w.Code, w.Body)
	}
	b.RemoveStep(stepID)
	b.mu.Lock()
	_, cachedIt := b.cache[connKey{stepID, "a"}]
	b.mu.Unlock()
	if cachedIt {
		t.Fatal("a removed principal's credential is still cached")
	}
	if w := stepCall(b, tok, "a"); w.Code != http.StatusForbidden {
		t.Fatalf("removed principal: status %d: %s", w.Code, w.Body)
	}
	tok = addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	*now = now.Add(16 * time.Minute)
	if w := stepCall(b, tok, "a"); w.Code != http.StatusForbidden {
		t.Fatalf("expired principal: status %d: %s", w.Code, w.Body)
	}
	if fm.callCount() != 1 {
		t.Fatalf("%d mints, want only the live principal's one", fm.callCount())
	}
	for _, r := range rec.snapshot() {
		if r.Outcome == OutcomeMinted && r.SessionID == stepID && r.Time.After(time.Unix(1_800_000_000, 0)) {
			t.Fatalf("minted after the principal was gone: %+v", r)
		}
	}
}

// A grant that is not fully specified, or whose policy cannot be built, is
// refused before anything can mint.
func TestAddStepRefusesABadGrant(t *testing.T) {
	b, _, _, _ := setup(t, nil)
	good := StepConn{Conn: connA(), Actions: stepActions}
	bad := map[string]StepGrant{
		"bad id":          {ID: "step-xyz", Box: stepBox, Instance: stepInst, Conns: []StepConn{good}, TTL: time.Minute},
		"session id":      {ID: "claude-3", Box: stepBox, Instance: stepInst, Conns: []StepConn{good}, TTL: time.Minute},
		"other box":       {ID: stepID, Box: "ab-step-0000000000000000", Instance: stepInst, Conns: []StepConn{good}, TTL: time.Minute},
		"session box":     {ID: stepID, Box: testBox, Instance: stepInst, Conns: []StepConn{good}, TTL: time.Minute},
		"bad instance":    {ID: stepID, Box: stepBox, Instance: "x", Conns: []StepConn{good}, TTL: time.Minute},
		"no connection":   {ID: stepID, Box: stepBox, Instance: stepInst, TTL: time.Minute},
		"no ttl":          {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{good}},
		"no action":       {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{{Conn: connA()}}, TTL: time.Minute},
		"wildcard action": {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{{Conn: connA(), Actions: []string{"ce:*"}}}, TTL: time.Minute},
		// sso_direct has no allow-list policy, so AddStep's own action check is the only fence here.
		"wildcard sso_direct": {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{{Conn: config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}, Actions: []string{"ce:*"}}}, TTL: time.Minute},
		"twice one conn":      {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{good, good}, TTL: time.Minute},
		"invalid conn":        {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{{Conn: config.AWSConnection{Name: "x"}, Actions: stepActions}}, TTL: time.Minute},
		"policy too large":    {ID: stepID, Box: stepBox, Instance: stepInst, Conns: []StepConn{{Conn: connA(), Actions: manyActions(t, 120)}}, TTL: time.Minute},
	}
	for name, g := range bad {
		g.Approval = stepGrant().Approval // so that what is wrong is the only reason
		bad[name] = g
		if tok, err := b.AddStep(g); err == nil || tok != "" {
			t.Errorf("%s: AddStep = %q, %v; want refused", name, tok, err)
		}
	}
	if _, err := b.AddStep(bad["policy too large"]); err == nil || !strings.Contains(err.Error(), "STS allows") {
		t.Errorf("policy too large: %v, want refused for its size", err)
	}
	tok := addStep(t, b, stepGrant(good))
	if tok2, err := b.AddStep(stepGrant(good)); err == nil || tok2 != "" {
		t.Errorf("a live id was granted again: %q %v", tok2, err)
	}
	if w := stepCall(b, tok, "a"); w.Code != 200 {
		t.Fatalf("the first grant must still work: %d %s", w.Code, w.Body)
	}
}

// The identity class rule (awsscope.IdentityActionAllowed) holds at the
// broker too: a grant that never went through the manifest check is refused,
// on an assume_role and on an sso_direct connection (I2).
func TestAddStepRefusesIdentityWrites(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, _, _ := setup(t, nil)
	sso := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
	for _, a := range []string{
		"iam:UploadSSHPublicKey", "iam:ResetServiceSpecificCredential", "iam:UploadSigningCertificate",
		"iam:DeleteRolePermissionsBoundary", "iam:PutRolePermissionsBoundary", "iam:DetachRolePolicy", "iam:DeleteRolePolicy",
		"iam:CreateOpenIDConnectProvider", "iam:CreateSAMLProvider", "iam:CreateVirtualMFADevice", "iam:EnableMFADevice",
		"sso:CreateAccountAssignment", "sso:PutInlinePolicyToPermissionSet", "identitystore:CreateGroupMembership",
		"organizations:CreateAccount", "organizations:AttachPolicy", "organizations:InviteAccountToOrganization",
		"sso-directory:CreateUser", "rolesanywhere:CreateTrustAnchor", "cognito-idp:AdminSetUserPassword",
		"cognito-identity:SetIdentityPoolRoles", "cognito-sync:SetIdentityPoolConfiguration",
		"iam:CreateAccessKey", "iam:PassRole", "iam:PutRolePolicy", "iam:CreatePolicyVersion",
		"sts:AssumeRole", "sts:AssumeRoleWithWebIdentity", "sts:AssumeRoleWithSAML", "sts:AssumeRoot",
		"sts:GetFederationToken", "sts:GetSessionToken", "sts:GetWebIdentityToken", "sts:GetServiceBearerToken",
		"sts:DecodeAuthorizationMessage", "iam:GenerateCredentialReport", "iam:SimulatePrincipalPolicy",
		"cognito-identity:GetCredentialsForIdentity", "cognito-identity:GetOpenIdToken",
		"cognito-identity:GetOpenIdTokenForDeveloperIdentity", "cognito-idp:GetTokensFromRefreshToken", "sso:GetRoleCredentials",
		"cognito-idp:DescribeUserPoolClient", "cognito-idp:DescribeIdentityProvider",
		"cognito-idp:GetIdentityProviderByIdentifier", "cognito-idp:ListUserPoolClientSecrets",
		"sso-oauth:CreateToken", "sso-oauth:CreateTokenWithIAM", "sso-oauth:RegisterClient", "sso-oauth:StartDeviceAuthorization",
	} {
		for _, v := range []string{a, strings.ToLower(a)} {
			for _, c := range []config.AWSConnection{connA(), sso} {
				g := stepGrant(StepConn{Conn: c, Actions: []string{"ce:GetCostAndUsage", v}})
				tok, err := b.AddStep(g)
				if err == nil || tok != "" || !strings.Contains(err.Error(), "may only read") {
					t.Errorf("%s on %s: AddStep = %q, %v; want refused by the identity rule", v, c.Name, tok, err)
				}
				if err == nil {
					b.RemoveStep(stepID)
				}
			}
		}
	}
	if fm.callCount() != 0 {
		t.Fatalf("%d mints", fm.callCount())
	}
	// The reads and sts:GetCallerIdentity are still granted.
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: []string{"ce:GetCostAndUsage", "sts:GetCallerIdentity", "iam:ListRoles"}}))
	if w := stepCall(b, tok, "a"); w.Code != 200 {
		t.Fatalf("a read-only grant: %d %s", w.Code, w.Body)
	}
}

// An action that is no harmless read is refused at the broker as well, on both
// kinds of connection: on sso_direct no session policy would hold it back.
func TestAddStepRefusesWhatIsNoRead(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, _, _ := setup(t, nil)
	sso := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
	for _, a := range []string{"ssm:SendCommand", "ssm:sendcommand", "s3:PutBucketPolicy", "kms:CreateGrant", "ecr:GetAuthorizationToken",
		"sts:GetAccessKeyInfo", "states:GetActivityTask", "s3:GetObject", "secretsmanager:GetSecretValue", "ce:GetNoSuchThing"} {
		for _, c := range []config.AWSConnection{connA(), sso} {
			tok, err := b.AddStep(stepGrant(StepConn{Conn: c, Actions: []string{"ce:GetCostAndUsage", a}}))
			if err == nil || tok != "" || !strings.Contains(err.Error(), awsprobe.AppReadRule) {
				t.Errorf("%s on %s: AddStep = %q, %v; want refused with the read rule", a, c.Name, tok, err)
			}
			if err == nil {
				b.RemoveStep(stepID)
			}
		}
	}
	if fm.callCount() != 0 {
		t.Fatalf("%d mints", fm.callCount())
	}
}

// manyActions are n actions an app may declare.
func manyActions(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for _, a := range awsprobe.Expand("ec2:Describe*") {
		if awsprobe.AppRead(a) == nil && len(out) < n {
			out = append(out, a)
		}
	}
	if len(out) != n {
		t.Fatalf("only %d actions, want %d", len(out), n)
	}
	return out
}

// The credential_process reply for a step is the same JSON a session gets.
func TestStepReplyIsCredentialProcessJSON(t *testing.T) {
	b, _, _, _ := setup(t, nil)
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	w := stepCall(b, tok, "a")
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["Version"] != float64(1) || out["AccessKeyId"] != "ASIAFAKE" {
		t.Fatalf("reply %s (%v)", w.Body, err)
	}
}

// darwin: no per-box listener; the step box is identified by its address on
// the egress network, as a session box is (BoxSource).
func TestStepMintOnDarwinByBoxAddress(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	stepAddr := netip.MustParseAddr("172.29.72.9")
	src := &fakeBoxSource{ok: func(boxName string, a netip.Addr) bool { return boxName == stepBox && a == stepAddr }}
	b.SetBoxSource(src)
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	post := func(remote string) int {
		r := httptest.NewRequest(http.MethodPost, "/v1/credentials", strings.NewReader(`{"name":"a"}`))
		r.RemoteAddr = remote
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		b.Handler().ServeHTTP(w, r)
		return w.Code
	}
	if c := post("172.29.72.8:40000"); c != http.StatusForbidden {
		t.Fatalf("from another address: %d", c)
	}
	if c := post("172.29.72.9:40000"); c != 200 || fm.callCount() != 1 {
		t.Fatalf("from the step box: %d, %d mints", c, fm.callCount())
	}
}

func stepHooks(t *testing.T, goos string) (Hooks, *fakeMinter, string) {
	t.Helper()
	root := shortDir(t)
	b, fm, _, _ := setup(t, nil)
	var ep Endpoint
	if goos == "linux" {
		var err error
		if ep, err = Listen("linux", root, 0, proxyline.Key{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ep.Listener.Close() })
		ep.Boxes.Start(func(l net.Listener) { go (&http.Server{BaseContext: BaseContext, Handler: b.Handler()}).Serve(l) })
		t.Cleanup(ep.Boxes.Close)
	} else {
		ep = Endpoint{BoxURL: "http://172.29.72.1:9999"}
	}
	return Hooks{B: b, StateRoot: root, EP: ep}, fm, root
}

func envOf(env []string, name string) (string, bool) {
	for _, kv := range env {
		if n, v, _ := strings.Cut(kv, "="); n == name {
			return v, true
		}
	}
	return "", false
}

func TestStepAccessGivesTheBoxItsBrokerWay(t *testing.T) {
	h, fm, root := stepHooks(t, "linux")
	g := stepGrant(StepConn{Conn: connA(), Actions: stepActions})
	ms, env, err := h.StepAccess(g)
	if err != nil {
		t.Fatal(err)
	}
	bindDir := filepath.Join(root, "broker", "binding-"+config.Bindings{AWSConns: []config.AWSConnection{connA()}}.Hash())
	sockDir := filepath.Join(root, "broker", "b", stepHex)
	if len(ms) != 2 || ms[0] != (box.Mount{Host: bindDir, Box: BoxDir}) || ms[1] != (box.Mount{Host: sockDir, Box: SockBoxDir}) {
		t.Fatalf("mounts %+v", ms)
	}
	for _, f := range []string{"agentbox-cred.js", "aws-config"} {
		if _, err := os.Stat(filepath.Join(bindDir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	for name, want := range map[string]string{"AWS_CONFIG_FILE": BoxDir + "/aws-config", "AWS_PROFILE": "a",
		"AWS_REGION": "ap-southeast-1", "AGENTBOX_BROKER": h.EP.BoxURL} {
		if v, ok := envOf(env, name); !ok || v != want {
			t.Errorf("env %s = %q, want %q (%v)", name, v, want, env)
		}
	}
	tok, ok := envOf(env, TokenEnv)
	if !ok {
		t.Fatalf("no %s in %v", TokenEnv, env)
	}
	// The token mints over the box's own socket, for its connection only.
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(sockDir, "s"))
	}}, Timeout: 5 * time.Second}
	mint := func(conn string) int {
		req, _ := http.NewRequest(http.MethodPost, "http://broker/v1/credentials", strings.NewReader(`{"name":"`+conn+`"}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := mint("a"); s != 200 || fm.callCount() != 1 {
		t.Fatalf("mint over the step socket: %d, %d mints", s, fm.callCount())
	}
	h.EndStep(stepID)
	if _, err := os.Lstat(sockDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the step box's socket directory after EndStep: %v", err)
	}
	if h.B.stepOf(stepID) != nil {
		t.Fatal("the principal outlived EndStep")
	}
}

// A session's own listing in the shared binding dir is not the step's to
// overwrite: only the helper and aws-config are written.
func TestStepAccessLeavesTheSessionListingAlone(t *testing.T) {
	h, _, root := stepHooks(t, "darwin")
	bs := config.Bindings{AWSConns: []config.AWSConnection{connA()}}
	dir, err := EnsureBindingDir(root, bs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, AWSListFile), []byte("session listing"), 0o600); err != nil {
		t.Fatal(err)
	}
	ms, _, err := h.StepAccess(stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	if err != nil {
		t.Fatal(err)
	}
	defer h.EndStep(stepID)
	// darwin: no socket to mount, the box is found by its address.
	if len(ms) != 1 || ms[0] != (box.Mount{Host: dir, Box: BoxDir}) {
		t.Fatalf("mounts %+v", ms)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, AWSListFile)); string(b) != "session listing" {
		t.Fatalf("aws.json = %q, the step overwrote the session's listing", b)
	}
}

// On any failure nothing is held: no principal, no socket.
func TestStepAccessHoldsNothingOnFailure(t *testing.T) {
	h, _, root := stepHooks(t, "linux")
	if _, _, err := h.StepAccess(stepGrant()); err == nil {
		t.Fatal("a grant with no connection was accepted")
	}
	h.EP.Boxes.Close() // the next Acquire fails
	if _, _, err := h.StepAccess(stepGrant(StepConn{Conn: connA(), Actions: stepActions})); err == nil {
		t.Fatal("StepAccess with no socket to give succeeded")
	}
	if h.B.stepOf(stepID) != nil {
		t.Fatal("a principal was left after the failure")
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "broker", "b")); len(ents) != 0 {
		t.Fatalf("socket dirs left: %v", ents)
	}
}

// A principal removed while its mint is with STS gets nothing: the credential
// is not handed out or cached, and the audit says why.
func TestStepMintRacingRemoval(t *testing.T) {
	b, fm, rec, _ := setup(t, nil)
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	fm.hook = func(MintInput) { b.RemoveStep(stepID) }
	w := stepCall(b, tok, "a")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "ASIA") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	b.mu.Lock()
	_, cachedIt := b.cache[connKey{stepID, "a"}]
	b.mu.Unlock()
	if cachedIt {
		t.Fatal("a credential minted for a removed principal was cached")
	}
	// Written after the removal, so the tier comes from the row itself.
	if r := lastRow(rec); r.Outcome != OutcomeSTSError || r.Error != whyStepGoneMint || !r.Expires.IsZero() || r.Tier != TierBox {
		t.Fatalf("last row %+v", r)
	}
}

// The sso_direct counterpart (m1): a principal removed while its flight is
// minting gets nothing either. The permission-set credential is not handed to
// the waiting request or cached, and the audit says why.
func TestStepSSODirectMintRacingRemoval(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	b.SetGate((&fakeGate{results: []awsprobe.GateResult{readOnly()}}).fn)
	sso := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
	tok := addStep(t, b, stepGrant(StepConn{Conn: sso, Actions: stepActions}))
	fm.hook = func(MintInput) { b.RemoveStep(stepID) }
	w := stepCall(b, tok, "ro")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "ASIA") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if fm.callCount() != 1 {
		t.Fatalf("%d mints, want the one in flight", fm.callCount())
	}
	b.mu.Lock()
	_, cachedIt := b.cache[connKey{stepID, "ro"}]
	b.mu.Unlock()
	if cachedIt {
		t.Fatal("a credential minted for a removed principal was cached")
	}
	if r := lastRow(rec); r.Outcome != OutcomeSTSError || r.Error != whyStepGoneMint || !r.Expires.IsZero() ||
		r.Tier != TierBox || r.Mode != config.AWSModeSSODirect || r.SessionID != stepID || r.Entry != "ro" {
		t.Fatalf("last row %+v", r)
	}
}

// A non-sso_direct connection never mints without the step's allow-list: a
// principal whose policy is missing or empty is refused, audited, fail-closed.
func TestStepMintRefusesWithoutAPolicy(t *testing.T) {
	for name, edit := range map[string]func(p map[string]string){
		"missing": func(p map[string]string) { delete(p, "a") },
		"empty":   func(p map[string]string) { p["a"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			b, fm, rec, _ := setup(t, nil)
			tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
			edit(b.stepOf(stepID).policy)
			w := stepCall(b, tok, "a")
			var body struct{ Error string }
			decode(t, w, &body)
			if w.Code != http.StatusForbidden || body.Error != stepDeniedReply || fm.callCount() != 0 {
				t.Fatalf("status %d body %s, %d mints; want refused before any mint", w.Code, w.Body, fm.callCount())
			}
			r := lastRow(rec)
			if r.Outcome != OutcomeDeniedScope || r.Error != whyStepNoPolicy || r.SessionID != stepID ||
				r.Profile != "app:"+stepInst || r.Tier != TierBox || r.Entry != "a" {
				t.Fatalf("row %+v", r)
			}
		})
	}
}

// An unattended step never uses the Credentials screen's full-access
// acknowledgement (made for interactive sessions): without the instance's own
// (StepConn.Ack), a not-read-only permission set is refused.
func TestStepSSODirectIgnoresTheFullAccessAck(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	res := wideResult("s3:Put*")
	b.SetGate((&fakeGate{results: []awsprobe.GateResult{res}}).fn)
	sso := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
	a := awsprobe.NewAck(res, "alice", time.Unix(1700000000, 0).UTC())
	sso.FullAccessAck = &a
	tok := addStep(t, b, stepGrant(StepConn{Conn: sso, Actions: stepActions}))
	w := stepCall(b, tok, "ro")
	if w.Code == 200 || strings.Contains(w.Body.String(), "ASIAFAKE") {
		t.Fatalf("status %d: %s; an acknowledged full-access set must not reach a step", w.Code, w.Body)
	}
	r := lastRow(rec)
	if r.Outcome != OutcomeDeniedNotReadOnly || r.SessionID != stepID || r.Profile != "app:"+stepInst ||
		r.Entry != "ro" || r.FullAccess != "" {
		t.Fatalf("row %+v", r)
	}
	b.mu.Lock()
	n := len(b.cache)
	b.mu.Unlock()
	if n != 0 {
		t.Fatal("a refused credential was cached")
	}
}

// The other routes refuse a step token, and their "session gone" cleanup must
// not wipe the live step's state: otherwise a step box could reset its own
// mint rate limit (and cache) by calling them between mints.
func TestOtherRoutesLeaveALiveStepsStateAlone(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	if w := stepCall(b, tok, "a"); w.Code != 200 {
		t.Fatalf("mint: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/v1/github/token", "/v1/static/token", "/v1/aws/window", "/v1/mcp/x"} {
		callFrom(b, path, stepBox, tok, `{"name":"a"}`)
	}
	if w := stepCall(b, tok, "a"); w.Code != 200 || fm.callCount() != 1 {
		t.Fatalf("after the other routes: status %d, %d mints; want the cached credential", w.Code, fm.callCount())
	}
	b.mu.Lock()
	n := 0
	for k, ts := range b.mintTimes {
		if k.sid == stepID && k.kind == bucketAWSConn {
			n += len(ts)
		}
	}
	b.mu.Unlock()
	if n != 1 {
		t.Fatalf("the step's mint bucket holds %d, want its one mint", n)
	}
}

// Every row serveStep writes names its tier itself, without the recorder's
// lookup (which loses the step once RemoveStep runs, even mid-request).
func TestStepRowsCarryTheirOwnTier(t *testing.T) {
	b, _, rec, _ := setup(t, nil)
	b.rec = rec // the bare recorder: no lookup stamps a tier
	tok := addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	stepCall(b, b.Token(stepID, "0123456789abcdef0123456789abcdef"), "a") // another grant's nonce
	stepCall(b, tok, "b")                                                 // not its connection
	stepCall(b, tok, "a")                                                 // minted
	rec.mu.Lock()
	rows := append([]Row(nil), rec.rows...)
	rec.mu.Unlock()
	want := []Outcome{OutcomeDeniedSession, OutcomeDeniedScope, OutcomeMinted}
	if len(rows) != len(want) {
		t.Fatalf("rows %+v; want %v", rows, want)
	}
	for i, r := range rows {
		if r.Outcome != want[i] || r.Tier != TierBox {
			t.Errorf("row %d: outcome %s tier %q; want %s, tier box", i, r.Outcome, r.Tier, want[i])
		}
	}
}

// wideSSOConn is an sso_direct connection whose permission set the gate finds
// wider than read-only, acknowledged on the Credentials screen.
func wideSSOConn(name string, res awsprobe.GateResult) (config.AWSConnection, *awsprobe.Ack) {
	c := config.AWSConnection{Name: name, AWSBinding: *ssoDirectBinding()}
	a := awsprobe.NewAck(res, "alice", time.Unix(1700000000, 0).UTC())
	c.FullAccessAck = &a
	return c, &a
}

// With the instance's own acceptance the step mints (unnarrowed), and the
// audit row says it was the app's acknowledgement; it covers only the
// connection it was given for.
func TestStepSSODirectMintsUnderTheInstancesAck(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	res := wideResult("s3:Put*")
	b.SetGate((&fakeGate{results: []awsprobe.GateResult{res, res}}).fn)
	a, ack := wideSSOConn("ro", res)
	other, _ := wideSSOConn("ro2", res)
	tok := addStep(t, b, stepGrant(StepConn{Conn: a, Actions: stepActions, Ack: ack}, StepConn{Conn: other, Actions: stepActions}))
	w := stepCall(b, tok, "ro")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ASIAFAKE") {
		t.Fatalf("acked: status %d: %s", w.Code, w.Body)
	}
	r := lastRow(rec)
	if r.Outcome != OutcomeMinted || r.Profile != "app:"+stepInst || r.Entry != "ro" ||
		!strings.HasPrefix(r.FullAccess, "app acknowledgement "+ack.Digest()[:12]+": ") || !strings.Contains(r.FullAccess, "s3:Put*") {
		t.Fatalf("minted row %+v", r)
	}
	if fm.calls[0].Policy != "" {
		t.Fatalf("sso_direct mint carried a policy: %+v", fm.calls[0])
	}
	w = stepCall(b, tok, "ro2")
	if w.Code == 200 || strings.Contains(w.Body.String(), "ASIAFAKE") {
		t.Fatalf("an ack for ro covered ro2: status %d: %s", w.Code, w.Body)
	}
	if r := lastRow(rec); r.Outcome != OutcomeDeniedNotReadOnly || r.Entry != "ro2" || r.FullAccess != "" {
		t.Fatalf("ro2 row %+v", r)
	}
}

// An acknowledgement belongs to an sso_direct connection only.
func TestAddStepRefusesAnAckOnANarrowedConnection(t *testing.T) {
	b, _, _, _ := setup(t, nil)
	_, ack := wideSSOConn("x", wideResult("s3:Put*"))
	if tok, err := b.AddStep(stepGrant(StepConn{Conn: connA(), Actions: stepActions, Ack: ack})); err == nil || tok != "" {
		t.Fatalf("AddStep = %q, %v; want refused", tok, err)
	}
}

// A refused app step is told what fixes it for the app: reconfirm the app on
// the project page (its own acceptance is missing or old), or acknowledge on
// the Credentials screen first and then reconfirm the app (no acknowledgement
// covers the set). Never "acknowledge again on Credentials" alone, which lapses
// every app's acceptance of the connection.
func TestStepSSODirectRefusalSaysReconfirmTheApp(t *testing.T) {
	narrow, wide := wideResult("s3:Put*"), wideResult("s3:Put*", "iam:Create*")
	for name, tc := range map[string]struct {
		credsAck *awsprobe.GateResult // what the Credentials screen acknowledged (nil: none)
		stepAck  bool                 // the instance accepted that acknowledgement
		now      awsprobe.GateResult
		box      string
		host     string
	}{
		"app has not accepted":       {&narrow, false, narrow, boxStepNeedsAppAck, stepAppAckPrefix},
		"no credentials ack":         {nil, false, narrow, boxStepNeedsCredsAck, stepCredsAckPrefix},
		"set wider than both":        {&narrow, true, wide, boxStepNeedsCredsAck, stepCredsAckPrefix},
		"set wider than credentials": {&narrow, false, wide, boxStepNeedsCredsAck, stepCredsAckPrefix},
	} {
		t.Run(name, func(t *testing.T) {
			ssoDirectFiles(t)
			b, fm, rec, now := setup(t, nil)
			fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
			b.SetGate((&fakeGate{results: []awsprobe.GateResult{tc.now}}).fn)
			c := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
			sc := StepConn{Conn: c, Actions: stepActions}
			if tc.credsAck != nil {
				var ack *awsprobe.Ack
				sc.Conn, ack = wideSSOConn("ro", *tc.credsAck)
				if tc.stepAck {
					sc.Ack = ack
				}
			}
			tok := addStep(t, b, stepGrant(sc))
			w := stepCall(b, tok, "ro")
			var body struct{ Error string }
			decode(t, w, &body)
			if w.Code != http.StatusForbidden || body.Error != tc.box {
				t.Fatalf("status %d body %q; want 403 %q", w.Code, body.Error, tc.box)
			}
			r := lastRow(rec)
			if r.Outcome != OutcomeDeniedNotReadOnly || !strings.HasPrefix(r.Error, tc.host) || r.Tier != TierBox {
				t.Fatalf("row %+v; want error starting %q, tier box", r, tc.host)
			}
			for _, s := range []string{body.Error, r.Error} {
				if strings.Contains(s, "acknowledge again") || !strings.Contains(s, "reconfirm the app on the project page") {
					t.Errorf("%q: must send the person to reconfirm the app, never to re-acknowledge alone", s)
				}
			}
		})
	}
}

// The rows mintAndGate and the sso_direct rate limit write for a step carry
// their tier themselves (the recorder's lookup loses a removed step).
func TestStepSSODirectRowsCarryTheirOwnTier(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	b.rec = rec // the bare recorder: no lookup stamps a tier
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	b.SetGate((&fakeGate{results: []awsprobe.GateResult{readOnly()}}).fn)
	c := config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}
	tok := addStep(t, b, stepGrant(StepConn{Conn: c, Actions: stepActions}))
	stepCall(b, tok, "ro") // minted
	b.mu.Lock()
	b.cache = map[connKey]cached{}
	b.mu.Unlock()
	for i := 0; i < mintsPerMinute; i++ { // refused (the gate has no more answers), then rate-limited
		stepCall(b, tok, "ro")
	}
	rec.mu.Lock()
	rows := append([]Row(nil), rec.rows...)
	rec.mu.Unlock()
	seen := map[Outcome]bool{}
	for i, r := range rows {
		seen[r.Outcome] = true
		if r.Tier != TierBox {
			t.Errorf("row %d (%s) tier %q, want box", i, r.Outcome, r.Tier)
		}
	}
	for _, o := range []Outcome{OutcomeMinted, OutcomeDeniedNotReadOnly, OutcomeRateLimited} {
		if !seen[o] {
			t.Errorf("no %s row in %+v", o, rows)
		}
	}
}

// appStep is a broker with one live app step on one connection, for the tests
// that hold on both kinds of connection, and for the app's own role on one.
type appStep struct {
	b    *Broker
	fm   *fakeMinter
	rec  *memRec
	now  *time.Time
	ap   *fakeApprovals
	gate *fakeGate // sso_direct only
	sc   StepConn
	want permission.Target // the target of its credential
}

func (s *appStep) call(tok string) *httptest.ResponseRecorder {
	return stepCall(s.b, tok, s.sc.Conn.Name)
}

// isCached reports whether the step's connection has a cached credential.
func (s *appStep) isCached() bool {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	_, ok := s.b.cache[connKey{stepID, s.sc.Conn.Name}]
	return ok
}

// refusedPlainly fails unless w is the one static refusal, with no credential.
func refusedPlainly(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body map[string]string
	decode(t, w, &body)
	if w.Code != http.StatusForbidden || len(body) != 1 || body["error"] != stepDeniedReply {
		t.Fatalf("status %d body %s; want 403 with the static refusal only", w.Code, w.Body)
	}
}

func onBothKinds(t *testing.T, f func(t *testing.T, s *appStep)) {
	t.Run("assume_role", func(t *testing.T) {
		b, fm, rec, now := setup(t, nil)
		s := &appStep{b: b, fm: fm, rec: rec, now: now, ap: &fakeApprovals{}, sc: StepConn{Conn: connA(), Actions: stepActions},
			want: permission.Target{Provider: permission.ProviderAWS, Connection: "a", Account: "111111111111", Identity: connRoleA,
				Region: "ap-southeast-1", NarrowedBy: permission.PerTask, Actions: stepActions}}
		b.SetApprovals(s.ap)
		f(t, s)
	})
	t.Run("sso_direct", func(t *testing.T) {
		ssoDirectFiles(t)
		b, fm, rec, now := setup(t, nil)
		fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
		g := &fakeGate{results: []awsprobe.GateResult{readOnly(), readOnly(), readOnly()}}
		b.SetGate(g.fn)
		s := &appStep{b: b, fm: fm, rec: rec, now: now, ap: &fakeApprovals{}, gate: g,
			sc: StepConn{Conn: config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}, Actions: stepActions},
			want: permission.Target{Provider: permission.ProviderAWS, Connection: "ro", Account: "123456789012", Identity: "AWSReservedSSO_ReadOnly",
				Region: "ap-southeast-1", NarrowedBy: permission.NotNarrowed, Actions: stepActions}}
		b.SetApprovals(s.ap)
		f(t, s)
	})
	t.Run("the app's own role", func(t *testing.T) {
		b, fm, rec, now := setup(t, nil)
		s := &appStep{b: b, fm: fm, rec: rec, now: now, ap: &fakeApprovals{},
			sc: StepConn{Conn: connA(), Actions: stepActions, Unattended: ownRole()},
			want: permission.Target{Provider: permission.ProviderAWS, Connection: "a", Account: "111111111111", Identity: ownRoleARN,
				Region: "ap-southeast-1", NarrowedBy: permission.PremadeRole, Actions: stepActions}}
		b.SetApprovals(s.ap)
		f(t, s)
	})
}

// A step runs under a permission request, or not at all.
func TestStepNeedsAnApproval(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		for name, edit := range map[string]func(g *StepGrant){
			"no request":    func(g *StepGrant) { g.Approval.RequestID = "" },
			"no needs hash": func(g *StepGrant) { g.Approval.NeedsHash = "" },
			"none at all":   func(g *StepGrant) { g.Approval = StepApproval{} },
			"already ended": func(g *StepGrant) { g.Approval.Ends = *s.now },
		} {
			g := stepGrant(s.sc)
			edit(&g)
			if tok, err := s.b.AddStep(g); err == nil || tok != "" {
				t.Errorf("%s: AddStep = %q, %v; want refused", name, tok, err)
			}
		}
		s.b.SetApprovals(nil)
		if tok, err := s.b.AddStep(stepGrant(s.sc)); err == nil || tok != "" {
			t.Errorf("nothing to ask: AddStep = %q, %v; want refused", tok, err)
		}
		if s.b.stepOf(stepID) != nil {
			t.Fatal("a refused grant left a principal")
		}
	})
}

// The principal ends with the approval when that is sooner than its lifetime,
// and with its lifetime when the approval lasts longer or has no end.
func TestStepEndsWithTheApproval(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		const end = 10 * time.Minute
		for name, tc := range map[string]struct{ ttl, approval time.Duration }{
			"the approval ends first":  {time.Hour, end},
			"the lifetime ends first":  {end, time.Hour},
			"approved until I stop it": {end, 0},
		} {
			start := s.now.Add(time.Hour)
			*s.now = start
			g := stepGrant(s.sc)
			g.TTL = tc.ttl
			if tc.approval > 0 {
				g.Approval.Ends = start.Add(tc.approval)
			}
			tok := addStep(t, s.b, g)
			*s.now = start.Add(end - time.Second)
			if w := s.call(tok); w.Code != 200 {
				t.Fatalf("%s: a second before the end: %d %s", name, w.Code, w.Body)
			}
			*s.now = start.Add(end)
			refusedPlainly(t, s.call(tok))
			if r := lastRow(s.rec); r.Outcome != OutcomeDeniedSession || r.Error != whyNoStep || r.Request != stepReq {
				t.Fatalf("%s: row %+v", name, r)
			}
			s.b.RemoveStep(stepID)
		}
	})
}

// An approval that stops being usable while the step runs: the next request is
// refused, the cached credential included, whatever the error is.
func TestStoppedApprovalMakesNoCredential(t *testing.T) {
	for name, tc := range map[string]struct {
		stop error
		want Outcome
	}{
		"ended":            {permission.ErrEnded, OutcomeDeniedApproval},
		"not started":      {permission.ErrNotYet, OutcomeDeniedApproval},
		"stopped":          {fmt.Errorf("%w: it was stopped", permission.ErrNotApproved), OutcomeDeniedApproval},
		"a trial only":     {permission.ErrTrialOnly, OutcomeDeniedApproval},
		"other power":      {permission.ErrOtherPower, OutcomeDeniedApproval},
		"an unknown error": {errors.New("the store cannot be read"), OutcomeUnresolved}, // the approval said nothing
	} {
		stop := tc.stop
		t.Run(name, func(t *testing.T) {
			onBothKinds(t, func(t *testing.T, s *appStep) {
				tok := addStep(t, s.b, stepGrant(s.sc))
				if w := s.call(tok); w.Code != 200 || !s.isCached() {
					t.Fatalf("first: %d %s", w.Code, w.Body)
				}
				s.ap.mu.Lock()
				s.ap.refuse = func(int) error { return stop }
				s.ap.mu.Unlock()
				before := len(s.rec.snapshot())
				refusedPlainly(t, s.call(tok))
				rows := s.rec.snapshot()[before:]
				if len(rows) != 1 || rows[0].Outcome != tc.want || rows[0].Error != stop.Error() || rows[0].Entry != s.sc.Conn.Name {
					t.Fatalf("rows %+v; want one refusal that says %q", rows, stop)
				}
				if s.fm.callCount() != 1 {
					t.Fatalf("%d mints, want 1", s.fm.callCount())
				}
			})
		})
	}
}

// What the approval refused a step is kept for the run, as the check said it, and
// only while it stands: the box is told nothing.
func TestStepRefusedSaysWhatTheApprovalSaid(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		stop := fmt.Errorf("%w: it was stopped", permission.ErrNotApproved)
		g := stepGrant(s.sc)
		g.TTL, g.Approval.Ends = 2*time.Hour, s.now.Add(time.Hour)
		tok := addStep(t, s.b, g)
		if s.call(tok).Code != 200 || s.b.StepRefused(stepID) != nil {
			t.Fatalf("an allowed step: refused = %v", s.b.StepRefused(stepID))
		}
		s.ap.mu.Lock()
		s.ap.refuse = func(int) error { return stop }
		s.ap.mu.Unlock()
		refusedPlainly(t, s.call(tok))
		if err := s.b.StepRefused(stepID); err != stop {
			t.Fatalf("refused = %v; want the check's own error", err)
		}
		if err := s.b.StepRefused("step-ffffffffffffffff"); err != nil {
			t.Fatalf("another step: %v", err)
		}
		// A check that failed once and then allows: the step was not refused.
		s.ap.mu.Lock()
		s.ap.refuse = nil
		s.ap.mu.Unlock()
		if s.call(tok).Code != 200 || s.b.StepRefused(stepID) != nil {
			t.Fatalf("allowed again: refused = %v", s.b.StepRefused(stepID))
		}
		s.ap.mu.Lock()
		s.ap.refuse = func(int) error { return stop }
		s.ap.mu.Unlock()
		refusedPlainly(t, s.call(tok))
		// The end that comes after it does not take its words.
		*s.now = s.now.Add(time.Hour)
		refusedPlainly(t, s.call(tok))
		if err := s.b.StepRefused(stepID); err != stop {
			t.Fatalf("after the end: refused = %v; want the check's own error", err)
		}
		s.b.RemoveStep(stepID)
		if err := s.b.StepRefused(stepID); err != nil {
			t.Fatalf("a step that is gone: %v", err)
		}
	})
}

// checkFunc is an approval that answers a check itself.
type checkFunc func(t permission.Target) error

func (f checkFunc) Check(_ StepApproval, t permission.Target, _ time.Time) error { return f(t) }
func (checkFunc) Narrowing(string, string) (permission.Narrowing, error)         { return "", nil }
func (checkFunc) Narrowed(string, string) error                                  { return nil }
func (checkFunc) AppRole(string, string) (*UnattendedRole, error)                { return nil, nil }

// answers registers a step and returns a check of it that starts now and ends,
// with err, when finish is called.
func answers(t *testing.T) (b *Broker, begin func(connection string, err error) (finish func())) {
	b, _, _, _ = setup(t, nil)
	in, out := make(chan struct{}), map[string]chan error{}
	b.SetApprovals(checkFunc(func(tg permission.Target) error {
		answer := out[tg.Region]
		in <- struct{}{}
		return <-answer
	}))
	addStep(t, b, stepGrant(StepConn{Conn: connA(), Actions: stepActions}))
	sp := b.stepOf(stepID)
	return b, func(connection string, err error) func() {
		id, answer, done := fmt.Sprint(len(out)), make(chan error), make(chan struct{})
		out[id] = answer
		go func() { defer close(done); b.allowed(sp, permission.Target{Connection: connection, Region: id}) }()
		<-in
		return func() { answer <- err; <-done }
	}
}

// Requests of one step overlap: an answer that was read before a refusal does not
// take the refusal away, whichever of the two was asked first.
func TestAnOlderCheckDoesNotClearARefusal(t *testing.T) {
	stop := fmt.Errorf("%w: it was stopped", permission.ErrNotApproved)
	for name, refusedFirst := range map[string]bool{"asked before the refused one": false, "asked after it": true} {
		t.Run(name, func(t *testing.T) {
			b, begin := answers(t)
			var allow, refuse func()
			if refusedFirst {
				refuse = begin("a", stop)
				allow = begin("a", nil)
			} else {
				allow = begin("a", nil)
				refuse = begin("a", stop)
			}
			refuse()
			allow()
			if err := b.StepRefused(stepID); err != stop {
				t.Fatalf("refused = %v; want %v", err, stop)
			}
			begin("a", nil)() // asked after the refusal: it is allowed again
			if err := b.StepRefused(stepID); err != nil {
				t.Fatalf("allowed again: refused = %v", err)
			}
		})
	}
}

// A check that failed itself is what stopped the step only when nothing was
// answered after it, on any connection. It never takes the place of a real no.
func TestAnUnreadApprovalCountsOnlyAsTheLastAnswer(t *testing.T) {
	stop, unread := fmt.Errorf("%w: it was stopped", permission.ErrNotApproved), errors.New("disk I/O error")
	type said struct {
		connection string
		err        error
	}
	for name, tc := range map[string]struct {
		said []said
		want error
	}{
		"the last answer":         {[]said{{"a", nil}, {"a", unread}}, unread},
		"then allowed":            {[]said{{"a", unread}, {"a", nil}}, nil},
		"then another connection": {[]said{{"a", unread}, {"b", nil}}, nil},
		"after a no":              {[]said{{"a", stop}, {"a", unread}}, stop},
		"before a no":             {[]said{{"b", unread}, {"a", stop}}, stop},
		"a no, and then allowed":  {[]said{{"b", unread}, {"a", stop}, {"a", nil}}, nil},
		"a no elsewhere stands":   {[]said{{"a", stop}, {"b", nil}}, stop},
	} {
		t.Run(name, func(t *testing.T) {
			b, begin := answers(t)
			for _, s := range tc.said {
				begin(s.connection, s.err)()
			}
			if err := b.StepRefused(stepID); err != tc.want {
				t.Fatalf("refused = %v; want %v", err, tc.want)
			}
		})
	}
}

// A step whose approval ended is told apart from one whose lifetime is over,
// also when another step starts in between.
func TestStepRefusedByTheEndOfTheApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		ttl, approval time.Duration
		want          error
	}{
		"the approval ended": {time.Hour, 10 * time.Minute, permission.ErrEnded},
		"the lifetime ended": {10 * time.Minute, time.Hour, nil},
	} {
		t.Run(name, func(t *testing.T) {
			onBothKinds(t, func(t *testing.T, s *appStep) {
				g := stepGrant(s.sc)
				g.TTL, g.Approval.Ends = tc.ttl, s.now.Add(tc.approval)
				tok := addStep(t, s.b, g)
				*s.now = s.now.Add(10 * time.Minute)
				if tc.want != nil {
					other := stepGrant(s.sc)
					other.ID, other.Box = "step-ffffffffffffffff", "ab-step-ffffffffffffffff"
					addStep(t, s.b, other)
				}
				refusedPlainly(t, s.call(tok))
				if err := s.b.StepRefused(stepID); !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
					t.Fatalf("refused = %v; want %v", err, tc.want)
				}
			})
		})
	}
}

// The approval stops while the credential is being made: nothing is handed out
// or cached, and no row says that a credential was issued.
func TestStopDuringTheMint(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		stopped := false
		s.fm.hook = func(MintInput) { stopped = true }
		s.ap.refuse = func(int) error {
			if stopped {
				return permission.ErrNotApproved
			}
			return nil
		}
		tok := addStep(t, s.b, stepGrant(s.sc))
		refusedPlainly(t, s.call(tok))
		if s.isCached() {
			t.Fatal("the credential was cached")
		}
		rows := s.rec.snapshot()
		if s.fm.callCount() != 1 || len(rows) != 1 || rows[0].Outcome != OutcomeDeniedApproval || !rows[0].Expires.IsZero() ||
			!strings.HasPrefix(rows[0].Error, permission.ErrNotApproved.Error()) {
			t.Fatalf("%d mints, rows %+v", s.fm.callCount(), rows)
		}
	})
}

// The approval stops while the audit row is being written, which can wait for the
// store: the credential is withheld, and a second row says so.
func TestStopDuringTheAuditWrite(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		var stopped atomic.Bool
		s.rec.onRow = func(r Row) {
			if r.Outcome == OutcomeMinted {
				stopped.Store(true)
			}
		}
		s.ap.refuse = func(int) error {
			if stopped.Load() {
				return permission.ErrNotApproved
			}
			return nil
		}
		tok := addStep(t, s.b, stepGrant(s.sc))
		refusedPlainly(t, s.call(tok))
		if s.isCached() {
			t.Fatal("the credential was cached")
		}
		rows := s.rec.snapshot()
		if len(rows) != 2 || rows[0].Outcome != OutcomeMinted || rows[1].Outcome != OutcomeDeniedApproval || !rows[1].Expires.IsZero() ||
			rows[1].Error != permission.ErrNotApproved.Error()+whyApprovalMint || rows[1].Request != stepReq {
			t.Fatalf("rows %+v", rows)
		}
	})
}

// A check that panics, or does not answer, is a refusal at every point it is
// asked: the daemon goes on, and nothing leaves.
func TestCheckThatPanicsOrHangs(t *testing.T) {
	for name, tc := range map[string]struct {
		broken func(release chan struct{})
		want   error
	}{
		"panics":          {func(chan struct{}) { panic("a bug in the check") }, errCheckFailed},
		"ends its own":    {func(chan struct{}) { runtime.Goexit() }, errCheckFailed},
		"does not answer": {func(release chan struct{}) { <-release }, errCheckTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			for at := 1; at <= 3; at++ { // before the mint, after it, and after its row
				onBothKinds(t, func(t *testing.T, s *appStep) {
					release := make(chan struct{})
					defer close(release)
					s.b.approvalTimeout = 50 * time.Millisecond
					var calls atomic.Int32
					s.ap.hook = func() {
						if int(calls.Add(1)) == at {
							tc.broken(release)
						}
					}
					tok := addStep(t, s.b, stepGrant(s.sc))
					refusedPlainly(t, s.call(tok))
					if s.isCached() {
						t.Fatal("the credential was cached")
					}
					if r := lastRow(s.rec); r.Outcome != OutcomeUnresolved || !strings.HasPrefix(r.Error, tc.want.Error()) {
						t.Fatalf("check %d: row %+v; want %q", at, r, tc.want)
					}
					if w := s.call(tok); w.Code != 200 { // the next request is judged on its own
						t.Fatalf("check %d: the request after it: %d %s", at, w.Code, w.Body)
					}
				})
			}
		})
	}
}

// A shutdown does not wait for a check that does not answer.
func TestShutdownEndsAHangingCheck(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		release, asked := make(chan struct{}), make(chan struct{}, 3)
		defer close(release)
		s.b.approvalTimeout = time.Hour
		var calls atomic.Int32
		s.ap.hook = func() {
			if calls.Add(1) == 2 {
				asked <- struct{}{}
				<-release
			}
		}
		tok := addStep(t, s.b, stepGrant(s.sc))
		got := make(chan *httptest.ResponseRecorder, 1)
		go func() { got <- s.call(tok) }()
		<-asked
		s.b.StopProbes(10 * time.Millisecond)
		select {
		case w := <-got:
			refusedPlainly(t, w)
		case <-time.After(5 * time.Second):
			t.Fatal("the request still waits for the check")
		}
	})
}

// Two requests on one flight, and the approval stops before the gate is done:
// neither gets the credential, and it is refused once.
func TestStopRefusesEveryRequestOnOneFlight(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	g := &fakeGate{results: []awsprobe.GateResult{readOnly()}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	b.SetGate(g.fn)
	var stopped atomic.Bool
	ap := &fakeApprovals{refuse: func(int) error {
		if stopped.Load() {
			return permission.ErrNotApproved
		}
		return nil
	}}
	b.SetApprovals(ap)
	tok := addStep(t, b, stepGrant(StepConn{Conn: config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}, Actions: stepActions}))
	got := make(chan *httptest.ResponseRecorder, 2)
	go func() { got <- stepCall(b, tok, "ro") }()
	<-g.entered
	go func() { got <- stepCall(b, tok, "ro") }()
	waiting := func() (n int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, f := range b.ssoFlights {
			n += f.waiters
		}
		return n
	}
	for end := time.Now().Add(5 * time.Second); waiting() != 2; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d requests on the flight, want 2", waiting())
		}
	}
	stopped.Store(true)
	close(g.release)
	for range 2 {
		refusedPlainly(t, <-got)
	}
	b.mu.Lock()
	n := len(b.cache)
	b.mu.Unlock()
	rows := rec.snapshot()
	if n != 0 || fm.callCount() != 1 || len(rows) != 1 || rows[0].Outcome != OutcomeDeniedApproval {
		t.Fatalf("%d cached, %d mints, rows %+v", n, fm.callCount(), rows)
	}
}

// A box that asks in a loop is slowed down before the approval is read again.
func TestStepRequestsAreLimited(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		tok := addStep(t, s.b, stepGrant(s.sc))
		for i := range stepRequestsPerMinute {
			if w := s.call(tok); w.Code != 200 {
				t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
			}
		}
		asked := len(s.ap.asked())
		if w := s.call(tok); w.Code != http.StatusTooManyRequests || strings.Contains(w.Body.String(), "ASIA") {
			t.Fatalf("one more: %d %s", w.Code, w.Body)
		}
		if n := len(s.ap.asked()); n != asked {
			t.Fatal("the approval was read for a request over the limit")
		}
		if r := lastRow(s.rec); r.Outcome != OutcomeRateLimited || r.Request != stepReq || r.Entry != s.sc.Conn.Name {
			t.Fatalf("row %+v", r)
		}
		*s.now = s.now.Add(time.Minute)
		if w := s.call(tok); w.Code != 200 {
			t.Fatalf("a minute later: %d %s", w.Code, w.Body)
		}
	})
}

// The step's time is over when the mint comes back: nothing is handed out.
func TestStepEndsDuringTheMint(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		g := stepGrant(s.sc)
		g.Approval.Ends = s.now.Add(time.Minute)
		tok := addStep(t, s.b, g)
		s.fm.hook = func(MintInput) { *s.now = s.now.Add(2 * time.Minute) }
		refusedPlainly(t, s.call(tok))
		if s.isCached() {
			t.Fatal("the credential was cached")
		}
		if r := lastRow(s.rec); r.Outcome != OutcomeSTSError || r.Error != whyStepGoneMint {
			t.Fatalf("row %+v", r)
		}
	})
}

// The check gets the very credential, before the cache is read and again after
// it is made, with the time of each, and never while the broker is locked.
func TestCheckSeesWhatLeaves(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		s.ap.hook = func() {
			if !s.b.mu.TryLock() {
				t.Error("Check was called with the broker's lock held")
				return
			}
			s.b.mu.Unlock()
			if !s.b.steps.mu.TryLock() {
				t.Error("Check was called with the lock of the steps held")
				return
			}
			s.b.steps.mu.Unlock()
		}
		start := *s.now
		s.fm.hook = func(MintInput) { *s.now = s.now.Add(3 * time.Second) }
		g := stepGrant(s.sc)
		g.Approval.Trial, g.Approval.Ends = true, start.Add(time.Hour)
		tok := addStep(t, s.b, g)
		for range 2 { // the second is served from the cache
			if w := s.call(tok); w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
		}
		asks := s.ap.asked()
		if len(asks) != 4 || s.fm.callCount() != 1 {
			t.Fatalf("%d checks, %d mints; want 3 for the mint, 1 for the cached credential", len(asks), s.fm.callCount())
		}
		p := permission.Power{Targets: []permission.Target{s.want}}
		for i, a := range asks {
			got := a.t
			if (permission.Power{Targets: []permission.Target{got}}).Digest() != p.Digest() || got.Region != s.want.Region {
				t.Errorf("check %d: target %+v\nwant %+v", i, got, s.want)
			}
			if a.a.RequestID != stepReq || a.a.NeedsHash != g.Approval.NeedsHash || !a.a.Trial || !a.a.Ends.Equal(g.Approval.Ends) {
				t.Errorf("check %d: approval %+v", i, a.a)
			}
		}
		if !asks[0].now.Equal(start) || !asks[1].now.Equal(start.Add(3*time.Second)) {
			t.Errorf("asked at %v and %v; the second must be the time after the mint", asks[0].now, asks[1].now)
		}
	})
}

// A record that names other power, or a way of narrowing this step does not
// use, gives nothing, and nothing is minted for it.
func TestApprovalForOtherPowerMintsNothing(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		other := map[permission.Narrowing]permission.Narrowing{permission.PerTask: permission.NotNarrowed, permission.NotNarrowed: permission.PerTask,
			permission.PremadeRole: permission.PerTask}
		for name, edit := range map[string]func(p *permission.Target){
			"account":    func(p *permission.Target) { p.Account = "111122223333" },
			"identity":   func(p *permission.Target) { p.Identity += "2" },
			"connection": func(p *permission.Target) { p.Connection = "other" },
			"one action": func(p *permission.Target) { p.Actions = p.Actions[:1] },
			"narrowing":  func(p *permission.Target) { p.NarrowedBy = other[p.NarrowedBy] },
			"own app role": func(p *permission.Target) {
				if p.NarrowedBy = permission.PremadeRole; s.want.NarrowedBy == permission.PremadeRole {
					p.NarrowedBy = permission.NotNarrowed
				}
			},
		} {
			approved := s.want
			edit(&approved)
			s.ap.power = &permission.Power{Targets: []permission.Target{approved}}
			tok := addStep(t, s.b, stepGrant(s.sc))
			refusedPlainly(t, s.call(tok))
			if s.fm.callCount() != 0 {
				t.Errorf("another %s: %d mints", name, s.fm.callCount())
			}
			s.b.RemoveStep(stepID)
		}
	})
}

// sso_direct: the second check is about the role the gate read, so a sign-in
// that gave another permission set is refused although the profile names the
// approved one.
func TestStepSSODirectChecksTheRoleTheGateRead(t *testing.T) {
	for name, tc := range map[string]struct {
		role, caller, identity string
	}{
		"another set":    {strings.Replace(ssoRoleARN, "_ReadOnly_", "_Billing_", 1), "", "AWSReservedSSO_Billing"},
		"a longer name":  {strings.Replace(ssoRoleARN, "_ReadOnly_", "_ReadOnly_Admin_", 1), "", "AWSReservedSSO_ReadOnly_Admin"},
		"no known shape": {strings.Replace(ssoRoleARN, "_0123456789abcdef", "", 1), "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			ssoDirectFiles(t)
			b, fm, rec, now := setup(t, nil)
			fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
			res := readOnly()
			res.RoleARN = tc.role
			b.SetGate((&fakeGate{results: []awsprobe.GateResult{res}}).fn)
			ap := &fakeApprovals{power: &permission.Power{Targets: []permission.Target{{Provider: permission.ProviderAWS, Connection: "ro",
				Account: "123456789012", Identity: "AWSReservedSSO_ReadOnly", NarrowedBy: permission.NotNarrowed, Actions: stepActions}}}}
			b.SetApprovals(ap)
			tok := addStep(t, b, stepGrant(StepConn{Conn: config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}, Actions: stepActions}))
			refusedPlainly(t, stepCall(b, tok, "ro"))
			if n := len(b.cache); n != 0 || fm.callCount() != 1 {
				t.Fatalf("%d cached, %d mints", n, fm.callCount())
			}
			want := OutcomeDeniedApproval
			if tc.identity == "" { // the approval was not asked, so it refused nothing
				want = OutcomeUnresolved
			}
			if r := lastRow(rec); r.Outcome != want || r.RoleARN != tc.role {
				t.Fatalf("row %+v", r)
			}
			asks := ap.asked()
			if tc.identity == "" {
				if len(asks) != 1 {
					t.Fatalf("%d checks; a role that cannot be read is refused without asking", len(asks))
				}
				return
			}
			if len(asks) != 2 || asks[1].t.Identity != tc.identity {
				t.Fatalf("checks %+v; want the second for %s", asks, tc.identity)
			}
		})
	}
}

// A permission set that may not read its own role is known by its caller only:
// the acknowledged credential is checked as that caller.
func TestStepSSODirectChecksTheCallerWithoutARole(t *testing.T) {
	ssoDirectFiles(t)
	b, fm, _, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	res := awsprobe.GateResult{State: awsprobe.GateUnverified, Reason: awsprobe.ReasonMissingPerms, MissingPerms: []string{"iam:GetRole"}, Caller: ackCaller}
	b.SetGate((&fakeGate{results: []awsprobe.GateResult{res}}).fn)
	ap := &fakeApprovals{}
	b.SetApprovals(ap)
	c, ack := wideSSOConn("ro", res)
	tok := addStep(t, b, stepGrant(StepConn{Conn: c, Actions: stepActions, Ack: ack}))
	if w := stepCall(b, tok, "ro"); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if asks := ap.asked(); len(asks) != 3 || asks[1].t.Identity != "AWSReservedSSO_Admin" || asks[1].t.Account != "123456789012" {
		t.Fatalf("checks %+v", asks)
	}
}

// The host's profile is edited to another permission set while a credential is
// cached: the check is about the new set, and the old set's credential is not
// served under it.
func TestStepSSODirectProfileEditedWhileCached(t *testing.T) {
	dir := ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	billing := readOnly()
	billing.RoleARN = strings.Replace(ssoRoleARN, "_ReadOnly_", "_Billing_", 1)
	b.SetGate((&fakeGate{results: []awsprobe.GateResult{readOnly(), billing}}).fn)
	ap := &fakeApprovals{}
	b.SetApprovals(ap)
	tok := addStep(t, b, stepGrant(StepConn{Conn: config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}, Actions: stepActions}))
	if w := stepCall(b, tok, "ro"); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	cfg := filepath.Join(dir, "config")
	old, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(strings.Replace(string(old), "sso_role_name = ReadOnly", "sso_role_name = Billing", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := stepCall(b, tok, "ro"); w.Code != 200 || fm.callCount() != 2 {
		t.Fatalf("status %d, %d mints; want a new credential for the new set", w.Code, fm.callCount())
	}
	if asks := ap.asked(); len(asks) != 6 || asks[3].t.Identity != "AWSReservedSSO_Billing" || asks[4].t.Identity != "AWSReservedSSO_Billing" {
		t.Fatalf("checks %+v", asks)
	}
	// A profile that cannot be read says nothing about the credential: refused.
	if err := os.WriteFile(cfg, []byte("[profile other]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusedPlainly(t, stepCall(b, tok, "ro"))
	if n := len(ap.asked()); n != 6 {
		t.Fatalf("%d checks, want none for an unknown identity", n)
	}
	if r := lastRow(rec); r.Outcome != OutcomeUnresolved || r.Request != stepReq {
		t.Fatalf("row %+v; the approval refused nothing here", r)
	}
}

// The box is told the same static text whatever the approval says.
func TestApprovalRefusalTellsTheBoxNothing(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		secretWhy := fmt.Errorf("%w on 24 Mar 2027, request %s", permission.ErrEnded, stepReq)
		tok := addStep(t, s.b, stepGrant(s.sc))
		for _, from := range []int{1, 2, 3} { // before the mint, after it, and after its row
			s.ap.mu.Lock()
			s.ap.asks = nil
			s.ap.refuse = func(call int) error {
				if call >= from {
					return secretWhy
				}
				return nil
			}
			s.ap.mu.Unlock()
			*s.now = s.now.Add(2 * time.Second) // past the window in which refusals are counted, not written
			refusedPlainly(t, s.call(tok))
			if r := lastRow(s.rec); r.Outcome != OutcomeDeniedApproval || !strings.HasPrefix(r.Error, secretWhy.Error()) {
				t.Fatalf("row %+v; want the reason", r)
			}
		}
	})
}

// Every row of a step names the request it ran under, and a row about its
// credential says how that is narrowed; the audit store keeps both.
func TestRowNamesTheRequest(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		tok := addStep(t, s.b, stepGrant(s.sc))
		s.call(tok)                                                    // minted
		stepCall(s.b, tok, "zz")                                       // not its connection
		callFrom(s.b, "/v1/credentials", testBox, tok, `{"name":"a"}`) // not its box
		rows := s.rec.snapshot()
		if len(rows) != 3 {
			t.Fatalf("rows %+v", rows)
		}
		for i, r := range rows {
			if r.Request != stepReq {
				t.Errorf("row %d (%s) names the request %q", i, r.Outcome, r.Request)
			}
		}
		if rows[0].Outcome != OutcomeMinted || rows[0].Narrowed != s.want.NarrowedBy {
			t.Errorf("minted row %+v; want narrowed %s", rows[0], s.want.NarrowedBy)
		}
		a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		if err := a.Record(rows[0]); err != nil {
			t.Fatal(err)
		}
		got, err := a.StepRows(StepActor(stepInst), []string{stepID}, 10)
		if err != nil || len(got) != 1 || got[0].Request != stepReq || got[0].Narrowed != s.want.NarrowedBy {
			t.Fatalf("read back %+v, %v", got, err)
		}
	})
}

// A mint that names an app role is refused by the minter itself: it only knows
// how to sign with the person's sign-in.
func TestMinterRefusesAnUnattendedMint(t *testing.T) {
	ssoDirectFiles(t)
	for _, mode := range []string{"", config.AWSModeSSODirect} {
		_, err := STSMinter{}.Mint(t.Context(), MintInput{SourceProfile: "sso-ro", Region: "ap-southeast-1", RoleARN: connRoleA, Mode: mode,
			Unattended: &UnattendedRole{Connection: "a"}})
		var me *MintError
		if !errors.As(err, &me) || me.Code != codeUnattended {
			t.Errorf("mode %q: %v; want refused", mode, err)
		}
	}
}
