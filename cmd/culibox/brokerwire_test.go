package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
)

const wireNonce = "0123456789abcdef0123456789abcdef"

// wireBox is the box the wire tests' sessions run in.
const wireBox = "ab-box-0123456789ab"

// boxSock takes svc's broker socket for box (what a bound spawn does) and
// returns its path. The reference is never released: Stop closes every socket.
func boxSock(t *testing.T, svc *brokerService, box string) string {
	t.Helper()
	m, err := svc.Hooks.AcquireBox(box)
	if err != nil || len(m) != 1 {
		t.Fatalf("AcquireBox(%s) = %+v, %v", box, m, err)
	}
	return filepath.Join(m[0].Host, "s")
}

func wireBinding() *config.AWSBinding {
	return &config.AWSBinding{SourceProfile: "no-such-profile", RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent",
		Region: "ap-southeast-1", S3Read: []string{"culishop-tfstate"}}
}

// postCreds sends one credential request over the broker's unix socket.
func postCreds(t *testing.T, sock, token string) int {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	req, _ := http.NewRequest(http.MethodPost, "http://broker/v1/credentials", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestStartBrokerServesAuditsAndStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	// A throwaway data dir and an AWS config that cannot reach the real host's:
	// the mint below must fail locally, never call STS.
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	dataDir := shortRoot(t) // holds broker/sock/broker.sock and broker/b/<hex>/s

	sessions := map[string]*session.Session{
		"claude-3": {ID: "claude-3", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, AWS: wireBinding(), BrokerNonce: wireNonce},
		"claude-4": {ID: "claude-4", Agent: "claude", Runtime: config.RuntimeHost, AWS: wireBinding(), BrokerNonce: wireNonce},
	}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(id string) (session.Info, bool) {
			if _, ok := sessions[id]; !ok {
				return session.Info{}, false
			}
			return session.Info{ID: id, AWS: &session.AWSInfo{Label: "x"}}, true
		}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			svc.Stop(context.Background())
		}
	}()

	// The secret persisted (32 bytes, 0600), the audit store exists, the socket is 0600.
	if fi, err := os.Stat(filepath.Join(dataDir, "broker.secret")); err != nil || fi.Size() != 32 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("broker.secret: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "audit.db")); err != nil {
		t.Fatalf("audit.db: %v", err)
	}
	sock := boxSock(t, svc, wireBox)
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket: %v %v", fi, err)
	}
	// The shared socket (the one boxes from before the per-box sockets mount)
	// still exists too.
	shared := filepath.Join(dataDir, "broker", "sock", "broker.sock")
	if fi, err := os.Stat(shared); err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("shared socket: %v %v", fi, err)
	}

	// The handler is attached and signs with the persisted secret.
	if got := postCreds(t, sock, "garbage"); got != http.StatusUnauthorized {
		t.Errorf("garbage token: %d want 401", got)
	}
	if got := postCreds(t, sock, svc.Hooks.Token("claude-3", strings.Repeat("b", 32))); got != http.StatusForbidden {
		t.Errorf("another spawn's nonce: %d want 403", got)
	}
	if got := postCreds(t, sock, svc.Hooks.Token("claude-4", wireNonce)); got != http.StatusForbidden {
		t.Errorf("host-tier session: %d want 403 (lookup must report Boxed from Runtime)", got)
	}
	// The live boxed session with its own nonce passes the lookup (Nonce, Boxed,
	// Live and AWS all filled) and reaches the minter, which fails on the missing
	// source profile: 502, not 401/403.
	if got := postCreds(t, sock, svc.Hooks.Token("claude-3", wireNonce)); got != http.StatusBadGateway {
		t.Fatalf("live boxed session: %d want 502 from the minter", got)
	}

	// The status route sees the failed mint through the audit store.
	st, ok := svc.Status.AWSStatus("claude-3")
	if !ok {
		t.Fatal("no status for a bound session")
	}
	raw, _ := json.Marshal(st)
	if !strings.Contains(string(raw), "sts_error") {
		t.Errorf("status lacks the audited failed mint: %s", raw)
	}

	svc.Stop(context.Background())
	stopped = true
	for _, p := range []string{sock, shared} {
		if c, err := net.Dial("unix", p); err == nil {
			c.Close()
			t.Errorf("broker still accepting on %s after Stop", p)
		}
	}
	if _, err := os.Lstat(sock); err == nil {
		t.Error("the per-box socket file survived Stop")
	}
}

func TestStartBrokerReusesItsSecretAcrossRestarts(t *testing.T) {
	dataDir := shortRoot(t)
	get := func(string) (*session.Session, bool) { return nil, false }
	info := func(string) (session.Info, bool) { return session.Info{}, false }
	a, err := startBroker(dataDir, dataDir, "linux", 0, get, info, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tokA := a.Hooks.Token("claude-3", wireNonce)
	a.Stop(context.Background())
	b, err := startBroker(dataDir, dataDir, "linux", 0, get, info, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Stop(context.Background())
	if b.Hooks.Token("claude-3", wireNonce) != tokA {
		t.Fatal("tokens changed across a restart: a reattached box would lose its credentials")
	}
}

func TestStartBrokerRefusesAShortSecret(t *testing.T) {
	dataDir := t.TempDir()
	// A secret file of the wrong size and an unreadable one are both refused by
	// NewCookieAuth. Either way startBroker never runs on a short key.
	if err := os.Mkdir(filepath.Join(dataDir, "broker.secret"), 0o700); err != nil { // a directory: unreadable as a file
		t.Fatal(err)
	}
	_, err := startBroker(dataDir, dataDir, "linux", 0,
		func(string) (*session.Session, bool) { return nil, false }, func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if err == nil || errors.Is(err, errBrokerListen) || !strings.Contains(err.Error(), "broker secret") {
		t.Fatalf("err = %v, want a fatal broker secret error", err)
	}
}

func TestStartBrokerListenFailureIsNotFatal(t *testing.T) {
	dataDir := t.TempDir()
	// A plain file where the socket dir's parent must be makes Listen fail.
	if err := os.WriteFile(filepath.Join(dataDir, "broker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := startBroker(dataDir, dataDir, "linux", 0,
		func(string) (*session.Session, bool) { return nil, false }, func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if !errors.Is(err, errBrokerListen) {
		t.Fatalf("err = %v, want errBrokerListen", err)
	}
}

// guardrailUnverifiedLead is the start of the broker's refusal when the
// guardrail check could not run (the broker's msgGuardrailUnverifiedLead).
const guardrailUnverifiedLead = "CuliBox could not check the guardrail on this account's write role"

// The lookup the broker uses carries Exclusive from the session: without it
// every grant is refused "box is shared".
func TestBrokerLookupCarriesExclusive(t *testing.T) {
	dataDir := shortRoot(t)
	sessions := map[string]*session.Session{"aws-1": boundSess("aws-1"), "aws-2": boundSess("aws-2")}
	sessions["aws-1"].BrokerNonce = wireNonce
	sessions["aws-2"].BrokerNonce = wireNonce
	sessions["aws-2"].Exclusive = false
	lookAWSBefore := lookAWS
	lookAWS = func() (string, error) { return "", errors.New("none") }
	defer func() { lookAWS = lookAWSBefore }()
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop(context.Background())
	if svc.SSO != nil {
		t.Error("no aws CLI: the runner must be nil")
	}
	// The grant gets as far as the exclusive check only through the lookup's
	// Exclusive: a shared box is refused on it, an exclusive one is not.
	_, err = svc.Hooks.B.Elevate("aws-2", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie})
	if err == nil || !strings.Contains(err.Error(), "shared") {
		t.Errorf("non-exclusive session: %v", err)
	}
	// What serve's wiring installs (wireElevation); without it nothing is granted.
	svc.Hooks.B.SetClaimCheck(func(string) error { return nil })
	// The service broker mints with the real STS minter, which cannot mint the
	// read role here, so a window cannot get past the guardrail check (#392):
	// the refusal is the check's own (unverified), which proves the grant got
	// past the exclusive check, the point of this test.
	_, err = svc.Hooks.B.Elevate("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie})
	if !errors.Is(err, broker.ErrElevateRefused) || !strings.Contains(err.Error(), guardrailUnverifiedLead) {
		t.Errorf("exclusive live bound session must get as far as the guardrail check: %v", err)
	}
}

// The elevation service maps the grant's reason, confirm label and credential
// kind into the broker's request: three adjacent strings that a transposition
// would break silently.
func TestGrantMapsReasonLabelAndCredIntoTheBrokerRequest(t *testing.T) {
	dataDir := shortRoot(t)
	prod := boundSess("aws-1")
	prod.BrokerNonce = wireNonce
	prod.AWS.Prod, prod.AWS.Label = true, "x"
	sessions := map[string]*session.Session{"aws-1": prod}
	lookAWSBefore := lookAWS
	lookAWS = func() (string, error) { return "", errors.New("none") }
	defer func() { lookAWS = lookAWSBefore }()
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop(context.Background())
	blockMsg := ""
	e := elevationService{brk: svc.Hooks.B, get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		claim: func(context.Context, string, string) (box.GrantBlock, error) {
			return box.GrantBlock{Why: blockMsg}, nil
		}}
	svc.Hooks.B.SetClaimCheck(e.claimCheck)
	// The real broker can ask AWS to limit an SSO credential, whatever
	// apps_scoped_sso says: an app that was limited stays limited.
	if sc := reflect.ValueOf(svc.Hooks.B).Elem().FieldByName("scoper"); sc.IsNil() || sc.Elem().Type() != reflect.TypeOf(broker.STSScoper{}) {
		t.Error("the broker has no STSScoper")
	}

	refused := func(what, want string, err error) {
		t.Helper()
		if !errors.Is(err, broker.ErrElevateRefused) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v (want a refusal containing %q)", what, err, want)
		}
	}
	_, err = e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: strings.Repeat("r", 201), ConfirmLabel: "x", Cred: broker.CredCookie})
	refused("201-char reason", "one line", err)
	_, err = e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply", ConfirmLabel: "wrong", Cred: broker.CredCookie})
	refused("wrong label", "type the binding label", err)
	_, err = e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply", ConfirmLabel: "apply", Cred: broker.CredCookie}) // label and reason transposed would pass this
	refused("label equal to the reason", "type the binding label", err)
	_, err = e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply", ConfirmLabel: "x", Cred: broker.CredBearer})
	refused("bearer credential", "signed-in browser", err)

	blockMsg = "another box (instance PROD) uses /w/proj"
	_, err = e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply", ConfirmLabel: "x", Cred: broker.CredCookie})
	refused("claim check", blockMsg, err)
	if strings.Contains(err.Error(), "could not check") {
		t.Errorf("the claim-check message was replaced: %v", err)
	}

	blockMsg = ""
	// A correct request passes every check above; the service broker's real STS
	// minter then cannot mint the read role, so the guardrail check is the only
	// thing left to refuse it (#392).
	_, err = e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply vpc", ConfirmLabel: "x", Cred: broker.CredCookie})
	refused("a correct grant", guardrailUnverifiedLead, err)
}

// Stop closes the sign-in runner before the audit store: a flow it kills writes
// its sso_login_failed row while the store is still open.
func TestStopClosesTheSignInRunnerBeforeTheAuditStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in for the aws CLI")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "aws")
	// Prints a device code like the real CLI, then waits to be killed.
	script := "#!/bin/sh\ncat <<'EOF'\nBrowser will not be automatically opened.\nPlease visit the following URL:\n\n" +
		"https://d-0000000000.awsapps.com/start/#/device\n\nThen enter the code:\n\nABCD-EFGH\n\n" +
		"Alternatively, you may visit the following URL which will autofill the code upon loading:\n" +
		"https://d-0000000000.awsapps.com/start/#/device?user_code=ABCD-EFGH\nEOF\nexec /bin/sleep 600\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	lookAWSBefore := lookAWS
	lookAWS = func() (string, error) { return fake, nil }
	defer func() { lookAWS = lookAWSBefore }()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))

	dataDir := shortRoot(t)
	sessions := map[string]*session.Session{"aws-1": boundSess("aws-1")}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			svc.Stop(context.Background())
		}
	}()
	if svc.SSO == nil {
		t.Fatal("aws resolved but no runner")
	}
	brk := svc.Hooks.B
	es := elevationService{brk: brk, runner: svc.SSO, get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok }}
	st, err := es.SSOLogin("aws-1", "")
	if err != nil || st.Code != "ABCD-EFGH" {
		t.Fatalf("start: %+v %v", st, err)
	}
	svc.Stop(context.Background())
	stopped = true

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM approval_audit WHERE session_id = 'aws-1' AND action = 'sso_login_failed'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("sso_login_failed rows after Stop: %d (%v)", n, err)
	}
}

// A write window open when the daemon went down has no terminal approval row;
// startBroker writes one (`ended`), once, however many times it starts.
func TestStartBrokerClosesWindowsLeftOpenByTheLastRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	dataDir := shortRoot(t)
	seed, err := broker.OpenAudit(filepath.Join(dataDir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.RecordApproval(broker.ApprovalRow{Time: time.Now(), SessionID: "aws-1", Profile: "aws",
		AccountID: "123456789012", RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent-write",
		Action: broker.ActionGranted, Until: time.Now().Add(time.Hour), Minutes: 60, Reason: "apply", Cred: "cookie"}); err != nil {
		t.Fatal(err)
	}
	seed.Close()
	for i := 0; i < 2; i++ {
		svc, err := startBroker(dataDir, dataDir, "linux", 0,
			func(string) (*session.Session, bool) { return nil, false },
			func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		svc.Stop(context.Background())
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM approval_audit WHERE session_id = 'aws-1' AND action = 'ended'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("ended rows after two starts: %d (%v)", n, err)
	}
}

// A GitHub-bound live boxed session is the only shape that reaches the minter
// check in serveGitHubToken: an unknown session is refused with 403 before it.
func TestStartBrokerWiresGitHub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	sessions := map[string]*session.Session{
		"gh-1": {ID: "gh-1", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, BrokerNonce: wireNonce,
			GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"api"}}}}},
	}
	get := func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok }
	info := func(string) (session.Info, bool) { return session.Info{}, false }
	// The key file never exists: the minter loads keys lazily, so a configured
	// App fails at mint time (502), while an unconfigured broker answers 503.
	apps := []config.GitHubApp{{Name: "main", ClientID: "Iv1.x",
		PrivateKey: config.KeyRef{Type: "file", Path: "/no/such/agent-box-test.pem"}}}

	cases := []struct {
		name string
		apps []config.GitHubApp
		want int
		body string
	}{
		{"no apps: GitHub unconfigured", nil, http.StatusServiceUnavailable, "GitHub is not configured"},
		{"apps: minter wired", apps, http.StatusBadGateway, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := shortRoot(t)
			svc, err := startBroker(dataDir, dataDir, "linux", 0, get, info, tc.apps, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Stop(context.Background())
			sock := boxSock(t, svc, wireBox)
			code, body := postGHToken(t, sock, svc.Hooks.Token("gh-1", wireNonce))
			if code != tc.want {
				t.Fatalf("status %d (%s), want %d", code, body, tc.want)
			}
			if tc.body != "" && !strings.Contains(body, tc.body) {
				t.Fatalf("body %q lacks %q", body, tc.body)
			}
		})
	}
}

func postStaticToken(t *testing.T, sock, token, name string) (int, string) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	req, _ := http.NewRequest(http.MethodPost, "http://broker/v1/static/token", strings.NewReader(`{"name":"`+name+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func tokenEntry(name, path string) config.StaticToken {
	return config.StaticToken{Name: name, Value: config.KeyRef{Type: "file", Path: path}, Env: []string{"X_TOKEN"},
		Egress: []config.TokenEgress{{Host: "x.example.com"}}}
}

// A session carries the entries it was spawned with. One that static_tokens no
// longer defines is dropped from the broker's view of the session (the broker
// answers denied_scope), while a still-defined one is served.
func TestBrokerLookupDropsUndefinedEntries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	dataDir := shortRoot(t)
	valFile := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(valFile, []byte("tok-SECRET-1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept, old := tokenEntry("kept", valFile), tokenEntry("old", valFile)
	sessions := map[string]*session.Session{
		"tok-1": {ID: "tok-1", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, BrokerNonce: wireNonce, Tokens: []config.StaticToken{kept, old}},
	}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, []config.StaticToken{kept})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop(context.Background())
	sock := boxSock(t, svc, wireBox)
	tok := svc.Hooks.Token("tok-1", wireNonce)

	if code, body := postStaticToken(t, sock, tok, "kept"); code != http.StatusOK || !strings.Contains(body, "tok-SECRET-1234") {
		t.Fatalf("defined entry: status %d body %q", code, body)
	}
	code, body := postStaticToken(t, sock, tok, "old")
	if code != http.StatusForbidden || !strings.Contains(body, "no token entry named") {
		t.Fatalf("deleted entry: status %d body %q, want 403 denied_scope", code, body)
	}
	if strings.Contains(body, "tok-SECRET-1234") {
		t.Fatalf("a value leaked into a refusal: %q", body)
	}
}

func TestDefinedTokensFiltersTokensAndPATs(t *testing.T) {
	ts := &tokenSet{}
	ts.Set([]config.StaticToken{{Name: "a"}, {Name: "c"}})
	keep := definedTokens(ts)
	in := []config.StaticToken{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	got := keep(in)
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Fatalf("got %+v", got)
	}
	if keep(nil) != nil || definedTokens(nil)(in) != nil {
		t.Fatal("nothing to keep must be nil, so a session without tokens keeps its exact view")
	}
}

func TestTokenVarsListsEnvReferences(t *testing.T) {
	entries := []config.StaticToken{
		{Name: "a", Value: config.KeyRef{Type: "env", Var: "A_TOKEN"}},
		{Name: "b", Value: config.KeyRef{Type: "file", Path: "/x/b"}},
		{Name: "c", Value: config.KeyRef{Type: "env", Var: "C_TOKEN"}},
	}
	if got := strings.Join(tokenVars(entries), ","); got != "A_TOKEN,C_TOKEN" {
		t.Fatalf("tokenVars = %q", got)
	}
	if tokenVars(nil) != nil {
		t.Fatal("no entries, no vars")
	}
}

func TestEntryMCPCommandsAddsTheLauncher(t *testing.T) {
	entries := []config.StaticToken{
		{Name: "a"},
		{Name: "b", MCP: &config.TokenMCP{Server: "grafana", Command: "mcp-grafana"}},
		{Name: "c", MCP: &config.TokenMCP{Server: "sentry", Command: "mcp-server-sentry"}},
	}
	if got := strings.Join(entryMCPCommands(entries), ","); got != "agentbox-env,mcp-grafana,mcp-server-sentry" {
		t.Fatalf("entryMCPCommands = %q", got)
	}
	if entryMCPCommands(entries[:1]) != nil || entryMCPCommands(nil) != nil {
		t.Fatal("no entry server, nothing extra to probe")
	}
}

// A connection-bound session reaches the broker with its connections (the
// clone it was spawned with, even if aws_connections no longer defines them)
// and no inline binding.
func TestBrokerSessionViewCarriesAWSConns(t *testing.T) {
	s := boundSess("aws-1")
	s.AWS = nil
	s.AWSConns = []config.AWSConnection{{Name: "sbx-a", AWSBinding: *wireBinding()}}
	s.BrokerNonce = wireNonce
	v := brokerSessionView(s, definedTokens(nil))
	if v.AWS != nil || len(v.AWSConns) != 1 || v.AWSConns[0].Name != "sbx-a" || !v.Boxed || v.Nonce != wireNonce {
		t.Fatalf("view = %+v", v)
	}
}

func TestBrokerSessionViewCarriesBox(t *testing.T) {
	s := boundSess("aws-1")
	s.Box = wireBox
	s.BrokerNonce = wireNonce
	if v := brokerSessionView(s, definedTokens(nil)); v.Box != wireBox {
		t.Fatalf("view.Box = %q, want the session's box %q: the broker compares it with the presenting box", v.Box, wireBox)
	}
	s.Box = ""
	if v := brokerSessionView(s, definedTokens(nil)); v.Box != "" {
		t.Fatalf("view.Box = %q for a session with no box", v.Box)
	}
}

// #407: the broker is told the session's known start, so /v1/aws/window can
// tell a session that may predate its own start.
func TestBrokerSessionViewCarriesStart(t *testing.T) {
	s := boundSess("aws-1")
	s.Created = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if v := brokerSessionView(s, definedTokens(nil)); !v.Started.Equal(s.KnownStart()) || v.Started.IsZero() {
		t.Fatalf("view.Started = %v, want the session's known start %v", v.Started, s.KnownStart())
	}
}

// #360: a Host session whose bindings were delivered is a Host view (its token
// is honoured on its own host socket only); one that dropped them is not.
func TestBrokerSessionViewCarriesHost(t *testing.T) {
	s := boundSess("aws-1")
	s.Runtime, s.Box, s.Exclusive = config.RuntimeHost, "", false
	s.BrokerNonce = wireNonce
	s.HostBroker = true
	v := brokerSessionView(s, definedTokens(nil))
	if !v.Host || v.Boxed || v.Box != "" || v.Exclusive {
		t.Fatalf("host view = %+v, want Host and not Boxed, no box, not exclusive", v)
	}
	s.HostBroker = false
	if v := brokerSessionView(s, definedTokens(nil)); v.Host || v.Boxed {
		t.Fatalf("host session without its bindings: view = %+v, want neither Host nor Boxed", v)
	}
	if v := brokerSessionView(boundSess("aws-2"), definedTokens(nil)); v.Host || !v.Boxed {
		t.Fatalf("box view = %+v, want Boxed and not Host", v)
	}
}

// #375: a Host session that took GitHub from the machine login reaches the
// broker with no GitHub binding and no PATs, still as a Host view.
func TestBrokerSessionViewOfAMachineLoginKind(t *testing.T) {
	s := boundSess("aws-1")
	s.Runtime, s.Box, s.Exclusive = config.RuntimeHost, "", false
	s.BrokerNonce = wireNonce
	s.HostBroker = true
	s.GitHub, s.PATs = nil, nil
	v := brokerSessionView(s, definedTokens(nil))
	if v.GitHub != nil || v.PATs != nil || !v.Host {
		t.Fatalf("view = %+v, want Host with no GitHub and no PATs", v)
	}
}

// postCredsBody is postCreds with the reply body.
func postCredsBody(t *testing.T, sock, token string) (int, string) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	req, _ := http.NewRequest(http.MethodPost, "http://broker/v1/credentials", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// boxWireBroker starts a broker with one bound session, claude-3, in wireBox.
func boxWireBroker(t *testing.T) (*brokerService, string) {
	t.Helper()
	dataDir := shortRoot(t)
	sessions := map[string]*session.Session{
		"claude-3": {ID: "claude-3", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, AWS: wireBinding(), BrokerNonce: wireNonce},
	}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(id string) (session.Info, bool) {
			if _, ok := sessions[id]; !ok {
				return session.Info{}, false
			}
			return session.Info{ID: id, AWS: &session.AWSInfo{Label: "x"}}, true
		}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Stop(context.Background()) })
	return svc, dataDir
}

// The box a token is presented from is the box whose socket it arrives on: the
// token of a session in wireBox is refused on another box's socket, with an
// audit row the session's Access tab shows, and no credential.
func TestStartBrokerRefusesATokenOnAnotherBoxsSocket(t *testing.T) {
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	svc, _ := boxWireBroker(t)

	tok := svc.Hooks.Token("claude-3", wireNonce)
	other := boxSock(t, svc, "ab-box-bbbbbbbbbbbb")
	if got := postCreds(t, other, tok); got != http.StatusForbidden {
		t.Fatalf("a token presented on another box's socket: %d want 403", got)
	}
	st, ok := svc.Status.AWSStatus("claude-3")
	if !ok {
		t.Fatal("no status for a bound session")
	}
	if raw, _ := json.Marshal(st); !strings.Contains(string(raw), "denied_box") {
		t.Fatalf("the refusal is not audited as denied_box: %s", raw)
	}
	// The owning box's socket passes the box check and reaches the minter,
	// which fails on the missing source profile: 502, not 403.
	if got := postCreds(t, boxSock(t, svc, wireBox), tok); got != http.StatusBadGateway {
		t.Fatalf("the owning box: %d want 502 from the minter", got)
	}
}

// A box started before the per-box sockets still mounts the shared one. It is
// refused with a message that says to respawn, and the row says why.
func TestStartBrokerSharedSocketTellsTheBoxToRespawn(t *testing.T) {
	svc, dataDir := boxWireBroker(t)

	shared := filepath.Join(dataDir, "broker", "sock", "broker.sock")
	code, body := postCredsBody(t, shared, svc.Hooks.Token("claude-3", wireNonce))
	if code != http.StatusForbidden || !strings.Contains(body, "respawn this session") {
		t.Fatalf("shared socket: %d %q, want 403 with the respawn message", code, body)
	}
	st, ok := svc.Status.AWSStatus("claude-3")
	if !ok {
		t.Fatal("no status for a bound session")
	}
	if raw, _ := json.Marshal(st); !strings.Contains(string(raw), "denied_box") {
		t.Fatalf("the refusal is not audited as denied_box: %s", raw)
	}
}

// failListener is a listener whose Accept fails for good (not a close), the
// way a socket that went bad would; box makes it look like a per-box listener.
type failListener struct {
	box string
	err error
}

func (f failListener) Accept() (net.Conn, error) { return nil, f.err }
func (f failListener) Close() error              { return nil }
func (f failListener) Addr() net.Addr            { return &net.UnixAddr{Name: "test", Net: "unix"} }

type namedFailListener struct{ failListener }

func (f namedFailListener) BoxName() string { return f.box }

// captureLog returns what log.Printf wrote while fn ran.
func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	fn()
	return buf.String()
}

// A per-box socket that dies on its own is logged with its box, so the one
// broken box can be told from a broker that stopped; fail closed either way (a
// listener that is not serving answers nobody).
func TestServeBrokerNamesTheBoxWhenItsSocketStops(t *testing.T) {
	boom := errors.New("accept failed for good")
	srv := &http.Server{}
	got := captureLog(t, func() { serveBroker(srv, namedFailListener{failListener{box: wireBox, err: boom}}) })
	if !strings.Contains(got, "broker socket for box "+wireBox+" stopped") || !strings.Contains(got, boom.Error()) {
		t.Fatalf("log = %q, want the per-box message naming %s", got, wireBox)
	}
	if strings.Contains(got, "credential broker stopped") {
		t.Fatalf("a per-box socket stopping is not the broker stopping: %q", got)
	}

	// Any other listener (the shared socket, the darwin TCP one) keeps the old message.
	got = captureLog(t, func() { serveBroker(srv, failListener{err: boom}) })
	if !strings.Contains(got, "credential broker stopped") || strings.Contains(got, "broker socket for box") {
		t.Fatalf("log = %q, want the broker message", got)
	}

	// A listener that was closed (the box's last session left, or shutdown) is not an error.
	for _, closed := range []error{http.ErrServerClosed, net.ErrClosed} {
		got = captureLog(t, func() { serveBroker(srv, namedFailListener{failListener{box: wireBox, err: closed}}) })
		if got != "" {
			t.Fatalf("a closed listener (%v) was logged: %q", closed, got)
		}
	}
}

func TestBrokerServerTimeoutsAreSet(t *testing.T) {
	srv := newBrokerServer(http.NotFoundHandler())
	if srv.IdleTimeout != 30*time.Second || srv.ReadTimeout != 15*time.Second ||
		srv.ReadHeaderTimeout != 5*time.Second || srv.WriteTimeout != 30*time.Second || srv.BaseContext == nil {
		t.Fatalf("server = idle %v read %v header %v write %v basecontext %v",
			srv.IdleTimeout, srv.ReadTimeout, srv.ReadHeaderTimeout, srv.WriteTimeout, srv.BaseContext != nil)
	}
}

// shrinkBrokerTimeouts makes the broker's idle and read timeouts short for one test.
func shrinkBrokerTimeouts(t *testing.T, idle, read time.Duration) {
	t.Helper()
	oldIdle, oldRead := brokerIdleTimeout, brokerReadTimeout
	brokerIdleTimeout, brokerReadTimeout = idle, read
	t.Cleanup(func() { brokerIdleTimeout, brokerReadTimeout = oldIdle, oldRead })
}

// closedWithin reports whether the server ends c within d (EOF or a reset).
func closedWithin(c net.Conn, d time.Duration) bool {
	c.SetReadDeadline(time.Now().Add(d))
	buf := make([]byte, 512)
	for {
		if _, err := c.Read(buf); err != nil {
			var ne net.Error
			return !(errors.As(err, &ne) && ne.Timeout())
		}
	}
}

// A connection whose request was answered is not held for ever: on macOS one box
// opening many of them and idling would otherwise stall every other box.
func TestBrokerServerClosesAnIdleKeepAliveConnection(t *testing.T) {
	shrinkBrokerTimeouts(t, 150*time.Millisecond, 5*time.Second)
	svc, _ := boxWireBroker(t)
	c, err := net.DialTimeout("unix", boxSock(t, svc, wireBox), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "POST /v1/credentials HTTP/1.1\r\nHost: b\r\nAuthorization: Bearer garbage\r\nContent-Length: 0\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: "POST"})
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first request: %v %v", resp, err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if !closedWithin(c, 3*time.Second) {
		t.Fatal("the broker kept an idle keep-alive connection open past its idle timeout")
	}
}

// A client that sends its headers and then stalls the body is cut off.
func TestBrokerServerCutsAStalledRequestBody(t *testing.T) {
	shrinkBrokerTimeouts(t, 30*time.Second, 200*time.Millisecond)
	svc, _ := boxWireBroker(t)
	c, err := net.DialTimeout("unix", boxSock(t, svc, wireBox), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "POST /v1/static/token HTTP/1.1\r\nHost: b\r\nAuthorization: Bearer garbage\r\nContent-Length: 100\r\n\r\n{")
	if !closedWithin(c, 3*time.Second) {
		t.Fatal("the broker kept a connection with a stalled request body open past its read timeout")
	}
}

// The read timeout bounds receiving a request, not answering it: a mint that
// takes far longer than it must still finish, with its request context alive.
// (This is the measurement the timeout's value rests on, see newBrokerServer.)
func TestBrokerServerReadTimeoutDoesNotCutASlowHandler(t *testing.T) {
	shrinkBrokerTimeouts(t, 30*time.Second, 150*time.Millisecond)
	ctxErr := make(chan error, 1)
	srv := newBrokerServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond) // several read timeouts: a slow STS or GitHub mint
		ctxErr <- r.Context().Err()
		io.WriteString(w, "minted")
	}))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	defer srv.Close()
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Post("http://"+l.Addr().String(), "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "minted" {
		t.Fatalf("reply %q", b)
	}
	if err := <-ctxErr; err != nil {
		t.Fatalf("the request context was cancelled during a slow handler: %v", err)
	}
}

// noMCPEntries is a Library with no entries: a stream opens, and its first
// exchange is refused by the live check, never sent anywhere.
type noMCPEntries struct{}

func (noMCPEntries) Entry(string) (config.LibraryGrant, bool) { return config.LibraryGrant{}, false }
func (noMCPEntries) Token(string) (config.StaticToken, bool)  { return config.StaticToken{}, false }

// postMCP opens /v1/mcp/<entry> on sock with an empty body and returns the status.
func postMCP(t *testing.T, sock, entry, token string) int {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	req, _ := http.NewRequest(http.MethodPost, "http://broker/v1/mcp/"+entry, strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// A session whose only broker need is a Library entry that needs a token
// carries its grants to the broker, and its box, which has no binding, reaches
// the MCP route on its own socket: the stream opens. The same session without
// the grant is refused.
func TestBrokerSessionViewCarriesGrants(t *testing.T) {
	g := config.LibraryGrant{Name: "kb", URL: "https://kb.example.com/mcp", Host: "kb.example.com", Token: "kb-tok",
		Added: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	withGrant := &session.Session{ID: "claude-7", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, BrokerNonce: wireNonce,
		Library: []config.LibraryGrant{g}}
	v := brokerSessionView(withGrant, definedTokens(nil))
	if len(v.Library) != 1 || v.Library[0] != g || v.AWS != nil || v.GitHub != nil || len(v.Tokens) != 0 || !v.Boxed || v.Box != wireBox {
		t.Fatalf("view = %+v", v)
	}
	without := &session.Session{ID: "claude-8", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, BrokerNonce: wireNonce}
	if v := brokerSessionView(without, definedTokens(nil)); v.Library != nil {
		t.Fatalf("view.Library = %+v for a session with no grant", v.Library)
	}

	dataDir := shortRoot(t)
	sessions := map[string]*session.Session{"claude-7": withGrant, "claude-8": without}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(id string) (session.Info, bool) { _, ok := sessions[id]; return session.Info{ID: id}, ok }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Stop(context.Background()) })
	// Before the box's socket exists, so its server starts after this write.
	svc.Hooks.B.SetMCP(noMCPEntries{}, func(string) *http.Client { return &http.Client{} })
	sock := boxSock(t, svc, wireBox)
	if got := postMCP(t, sock, "kb", svc.Hooks.Token("claude-7", wireNonce)); got != http.StatusOK {
		t.Fatalf("a Library-only session on its box's socket: %d, want the stream (200)", got)
	}
	if got := postMCP(t, sock, "kb", svc.Hooks.Token("claude-8", wireNonce)); got != http.StatusForbidden {
		t.Fatalf("a session without the grant: %d, want 403", got)
	}
}

// mcpWireUpstream is the entry's server for the wire test: TLS, reached through
// the production client's shape (pinned transport, no redirect) with a dialer
// that answers with a public address and dials the test server. It counts
// requests and keeps the Authorization headers.
type mcpWireUpstream struct {
	srv  *httptest.Server
	n    atomic.Int64
	mu   sync.Mutex
	auth []string
	// h, when set, answers instead of the echo (after the request is counted).
	h http.HandlerFunc
}

func newMCPWireUpstream(t *testing.T) *mcpWireUpstream {
	t.Helper()
	u := &mcpWireUpstream{}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.n.Add(1)
		u.mu.Lock()
		u.auth = append(u.auth, r.Header.Get("Authorization"))
		u.mu.Unlock()
		if u.h != nil {
			u.h(w, r)
			return
		}
		var msg struct {
			ID json.RawMessage `json:"id"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &msg)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":{"ok":true}}`)
	}))
	u.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	return u
}

func (u *mcpWireUpstream) client(host string) *http.Client {
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", u.srv.Listener.Addr().String())
		},
	}
	tr := egress.PinnedTransport(host, d)
	pool := x509.NewCertPool()
	pool.AddCert(u.srv.Certificate())
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: host}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (u *mcpWireUpstream) auths() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.auth...)
}

// mcpWireStream is one open MCP stream over a box's socket.
type mcpWireStream struct {
	pw    *io.PipeWriter
	resp  *http.Response
	lines chan string
}

func openMCPWire(t *testing.T, sock, entry, token string) *mcpWireStream {
	t.Helper()
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	t.Cleanup(tr.CloseIdleConnections)
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, "http://broker/v1/mcp/"+entry, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		pw.Close()
		t.Fatal(err)
	}
	s := &mcpWireStream{pw: pw, resp: resp, lines: make(chan string, 16)}
	t.Cleanup(func() { pw.Close(); resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("MCP stream: status %d, want 200", resp.StatusCode)
	}
	go func() {
		br := bufio.NewReader(resp.Body)
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				close(s.lines)
				return
			}
			s.lines <- strings.TrimSuffix(l, "\n")
		}
	}()
	return s
}

// ask sends one JSON-RPC request line and returns the next non-heartbeat line.
func (s *mcpWireStream) ask(t *testing.T, id int) string {
	t.Helper()
	if _, err := io.WriteString(s.pw, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list"}`+"\n", id)); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case l, ok := <-s.lines:
			if !ok {
				t.Fatal("the stream ended before a reply")
			}
			if l != "" {
				return l
			}
		case <-deadline:
			t.Fatal("no reply within 10 s")
		}
	}
}

// mcpWireRig is a broker over boxWireBroker's shape with the Library wired to
// it by wireLibraryBroker, one bearer entry "kb", its token entry, and one
// session that loaded the grant.
type mcpWireRig struct {
	svc   *brokerService
	st    *library.Store
	up    *mcpWireUpstream
	sock  string
	token string
	tok   config.StaticToken
}

func newMCPWireRig(t *testing.T) *mcpWireRig { return newMCPWireRigWith(t, nil) }

// newMCPWireRigWith is the rig with the session's grant changed by mod and the
// extra token entries live next to the entry's own.
func newMCPWireRigWith(t *testing.T, mod func(*config.LibraryGrant), extra ...config.StaticToken) *mcpWireRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	dataDir := shortRoot(t)
	st, err := library.Open(dataDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry := library.Entry{Name: "kb", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://example.com/mcp"},
		Needs:  library.Needs{Auth: library.AuthBearer, Token: "kb-tok", Hosts: []string{"example.com"}},
		Added:  &library.Added{At: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), By: "browser:me"}}
	if err := st.Add(entry, "", "browser:me"); err != nil {
		t.Fatal(err)
	}
	live, ok := st.Get(library.KindMCP, "kb")
	if !ok {
		t.Fatal("the entry was not stored")
	}
	grant, ok := library.BearerGrant(live)
	if !ok {
		t.Fatal("no grant for a bearer entry")
	}
	if mod != nil {
		mod(&grant)
	}
	t.Setenv("KB_TOKEN_VALUE", "kb-secret-0001")
	tok := config.StaticToken{Name: "kb-tok", Value: config.KeyRef{Type: "env", Var: "KB_TOKEN_VALUE"},
		Egress: []config.TokenEgress{{Host: "example.com"}}}
	sessions := map[string]*session.Session{
		"claude-3": {ID: "claude-3", Agent: "claude", Runtime: config.RuntimeBox, Box: wireBox, BrokerNonce: wireNonce,
			Library: []config.LibraryGrant{grant}},
	}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(id string) (session.Info, bool) { _, ok := sessions[id]; return session.Info{ID: id}, ok },
		nil, append([]config.StaticToken{tok}, extra...))
	if err != nil {
		t.Fatal(err)
	}
	up := newMCPWireUpstream(t)
	var holder atomic.Pointer[tokenSet]
	// Before the box's socket exists, so its server starts after the wiring.
	wireLibraryBroker(svc, st, library.NewService(st, library.Fetcher{}, nil, dataDir, nil), nil, &holder, up.client)
	if holder.Load() != svc.Tokens {
		t.Fatal("the spawn hooks' token holder was not filled with the broker's token set")
	}
	return &mcpWireRig{svc: svc, st: st, up: up, sock: boxSock(t, svc, wireBox), token: svc.Hooks.Token("claude-3", wireNonce), tok: tok}
}

// The route answers end to end through the real wiring: a session's grant, the
// live Library entry and token entry, the broker's resolver and the pinned
// client's shape. The token reaches the server as a Bearer header and is in no
// reply to the box. Removing the entry, or the token, stops the next exchange
// with nothing sent upstream.
func TestBrokerWireMCPRoute(t *testing.T) {
	r := newMCPWireRig(t)
	t.Cleanup(func() { r.svc.Stop(context.Background()) })
	s := openMCPWire(t, r.sock, "kb", r.token)
	if got := s.ask(t, 1); got != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("reply %q", got)
	}
	if a := r.up.auths(); len(a) != 1 || a[0] != "Bearer kb-secret-0001" {
		t.Fatalf("upstream Authorization headers %q, want one Bearer with the token's value", a)
	}

	// The token entry is deleted from the live set: the next exchange refuses.
	r.svc.Tokens.Set(nil)
	got := s.ask(t, 2)
	if !strings.Contains(got, `"error"`) || strings.Contains(got, "kb-secret-0001") || r.up.n.Load() != 1 {
		t.Fatalf("after the token was removed: reply %q, upstream requests %d, want an error and still 1", got, r.up.n.Load())
	}
	r.svc.Tokens.Set([]config.StaticToken{r.tok})
	if got := s.ask(t, 3); !strings.Contains(got, `"result"`) {
		t.Fatalf("after the token came back: %q", got)
	}

	// The Library entry is removed: the next exchange refuses, nothing goes up.
	if err := r.st.Remove(library.KindMCP, "kb", "browser:me"); err != nil {
		t.Fatal(err)
	}
	before := r.up.n.Load()
	if got := s.ask(t, 4); !strings.Contains(got, `"error"`) || r.up.n.Load() != before {
		t.Fatalf("after the entry was removed: reply %q, upstream %d -> %d", got, before, r.up.n.Load())
	}
}

// A session that chose a token other than the entry's own, and whose server is
// named after the token: the route finds the grant by the server's name, checks
// the live entry "kb", sends the chosen token, and records which one.
func TestBrokerWireMCPChosenToken(t *testing.T) {
	alt := config.StaticToken{Name: "kb-alt", Value: config.KeyRef{Type: "env", Var: "KB_ALT_VALUE"},
		Egress: []config.TokenEgress{{Host: "example.com"}}}
	t.Setenv("KB_ALT_VALUE", "kb-secret-alt")
	r := newMCPWireRigWith(t, func(g *config.LibraryGrant) {
		g.Name, g.Entry, g.Token, g.Chosen = "kb-alt", "kb", alt.Name, true
	}, alt)
	t.Cleanup(func() { r.svc.Stop(context.Background()) })
	s := openMCPWire(t, r.sock, "kb-alt", r.token)
	if got := s.ask(t, 1); !strings.Contains(got, `"result"`) {
		t.Fatalf("reply %q", got)
	}
	if a := r.up.auths(); len(a) != 1 || a[0] != "Bearer kb-secret-alt" {
		t.Fatalf("upstream Authorization headers %q, want the chosen token's value", a)
	}
	// The entry's own server name is not in this session.
	if got := postMCP(t, r.sock, "kb", r.token); got != http.StatusForbidden {
		t.Fatalf("the entry's name: %d, want 403", got)
	}
}

// Shutdown ends the open MCP streams first: an MCP stream is never idle, so
// without that srv.Shutdown would wait for it until its own deadline.
func TestBrokerWireStopEndsMCPStreams(t *testing.T) {
	r := newMCPWireRig(t)
	s := openMCPWire(t, r.sock, "kb", r.token)
	if got := s.ask(t, 1); !strings.Contains(got, `"result"`) {
		t.Fatalf("reply %q", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	start := time.Now()
	go func() { r.svc.Stop(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop waited for the open MCP stream")
	}
	t.Logf("Stop took %v with a stream open", time.Since(start))
	select {
	case _, ok := <-s.lines:
		if ok {
			t.Fatal("a line after Stop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was still open after Stop")
	}
	// No goroutine of the stream is left: none is inside serveMCP or mcpfwd.
	var stacks string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		buf := make([]byte, 1<<20)
		stacks = string(buf[:runtime.Stack(buf, true)])
		if !strings.Contains(stacks, "broker.(*Broker).serveMCP") && !strings.Contains(stacks, "internal/mcpfwd.") {
			return
		}
	}
	t.Fatalf("a goroutine of the MCP stream outlived Stop:\n%s", stacks)
}

// Without a Library store the route is not wired: it answers 404, and a nil
// service or broker is left alone.
func TestBrokerWireMCPNeedsLibrary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	svc, _ := boxWireBroker(t)
	var holder atomic.Pointer[tokenSet]
	wireLibraryBroker(svc, nil, nil, nil, &holder, mcpPinnedClient)
	wireLibraryBroker(nil, nil, nil, nil, &holder, mcpPinnedClient)
	if got := postMCP(t, boxSock(t, svc, wireBox), "kb", svc.Hooks.Token("claude-3", wireNonce)); got != http.StatusNotFound {
		t.Fatalf("no store: %d, want 404", got)
	}
}

// The production client talks only to https://<host>:443 through the pinned
// dialer and never follows a redirect: the token cannot go anywhere else.
func TestMCPPinnedClient(t *testing.T) {
	c := mcpPinnedClient("example.com")
	if c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("the client follows redirects")
	}
	if c.Timeout != 0 {
		t.Fatalf("Timeout = %v: a stream is long, the route bounds each exchange", c.Timeout)
	}
	if tr, ok := c.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatalf("transport %T: the environment's proxy must never be read", c.Transport)
	}
	// The zero PinnedDialer refuses a local name before it resolves or dials
	// anything (localhost is "not a public host name", so this needs no
	// network); a private answer for a public-looking name is egress's own
	// pinned-dialer test (ErrPrivateAddress).
	req, _ := http.NewRequest(http.MethodPost, "https://localhost/mcp", strings.NewReader("{}"))
	if resp, err := mcpPinnedClient("localhost").Do(req); err == nil || !strings.Contains(err.Error(), "not a public host name") {
		if err == nil {
			resp.Body.Close()
		}
		t.Fatalf("localhost: %v, want a refusal as not a public host name", err)
	}
	for _, u := range []string{"https://other.example.org/mcp", "https://example.com:8443/mcp", "https://10.0.0.1/mcp"} {
		req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader("{}"))
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("%s: the client dialled a host it was not built for", u)
		}
	}
}

// wireLibraryTokens is what makes a bearer server addable: before it a check
// of a server that asks for a token lists no token entry; after it the live
// entry that may be sent to the host is listed, and an add verifies with the
// resolver's value and stores the entry.
func TestWireLibraryTokensReachesTheService(t *testing.T) {
	const value = "kb-secret-0002"
	t.Setenv("KB_TOKEN_VALUE", value+"\n") // a trailing newline, as a file-stored token has
	up := newMCPWireUpstream(t)
	up.h = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+value {
			w.Header().Set("WWW-Authenticate", `Bearer realm="kb"`)
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"kb","version":"1"}}}`)
	}
	dataDir := t.TempDir()
	st, err := library.Open(dataDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := library.NewService(st, library.Fetcher{}, up.client, dataDir, nil)
	tokens := &tokenSet{}
	tok := config.StaticToken{Name: "kb-tok", Value: config.KeyRef{Type: "env", Var: "KB_TOKEN_VALUE"},
		Egress: []config.TokenEgress{{Host: "example.com"}}}
	tokens.Set([]config.StaticToken{tok, {Name: "other", Value: config.KeyRef{Type: "env", Var: "KB_TOKEN_VALUE"},
		Egress: []config.TokenEgress{{Host: "elsewhere.example.org"}}}})

	check := func() library.CheckResult {
		res, err := svc.Check(context.Background(), library.CheckRequest{Address: "https://example.com/mcp"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Auth != library.AuthBearer {
			t.Fatalf("auth = %q, want bearer: %+v", res.Auth, res)
		}
		return res
	}
	if res := check(); len(res.Tokens) != 0 {
		t.Fatalf("before the wiring: tokens %+v", res.Tokens)
	}
	wireLibraryTokens(svc, tokens, nil)
	res := check()
	if len(res.Tokens) != 1 || res.Tokens[0].Name != "kb-tok" {
		t.Fatalf("after the wiring: tokens %+v, want only the entry that lists example.com", res.Tokens)
	}
	if _, err := svc.Add(context.Background(), res.Check, library.AddPick{Name: "kb", Token: "kb-tok"}, "browser:me"); err != nil {
		t.Fatalf("add: %v", err)
	}
	if e, ok := st.Get(library.KindMCP, "kb"); !ok || e.Needs.Token != "kb-tok" {
		t.Fatalf("stored = %+v, %v", e, ok)
	}
	if a := up.auths(); len(a) == 0 || a[len(a)-1] != "Bearer "+value {
		t.Fatalf("the verify sent %q, want the resolver's trimmed value", a)
	}
}
