package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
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

func stepGrant(conns ...StepConn) StepGrant {
	return StepGrant{ID: stepID, Box: stepBox, Instance: stepInst, Conns: conns, TTL: 15 * time.Minute}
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
	if _, _, err := h.StepAccess(StepGrant{ID: stepID, Box: stepBox, Instance: stepInst, TTL: time.Minute}); err == nil {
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
		if k.sid == stepID {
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
