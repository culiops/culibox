package broker

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const scopePolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"ce:GetCostAndUsage","Resource":"*"}]}`

// scopeCaller is a sign-in's own credential, good for some hours.
func scopeCaller() Creds {
	return Creds{AccessKeyID: "ASIACALLER", SecretAccessKey: "caller-secret", SessionToken: "caller-token",
		Expiration: time.Now().Add(4 * time.Hour).UTC().Truncate(time.Second)}
}

// The parts of a good answer, shaped like the sample in AWS's API reference.
const (
	scopeID     = "<AccessKeyId>ASIASCOPED</AccessKeyId>"
	scopeSecret = "<SecretAccessKey>scoped-secret</SecretAccessKey>"
	scopeToken  = "<SessionToken>scoped-token</SessionToken>"
	scopeCount  = "<ScopedPoliciesCount>1</ScopedPoliciesCount>"
	scopeARN    = "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_ReadOnly_0123456789abcdef/someone@example.com"
	scopeInfo   = "<SessionInfo><ScopedSessionId>AROAEXAMPLEID:someone@example.com</ScopedSessionId><Arn>" + scopeARN + "</Arn></SessionInfo>"
)

func scopeExpiry(at time.Time) string {
	return "<Expiration>" + at.UTC().Format(time.RFC3339) + "</Expiration>"
}

// scopeAnswer is a good answer that ends at exp, with each old, new pair of
// swaps replaced in it.
func scopeAnswer(exp time.Time, swaps ...string) string {
	return strings.NewReplacer(swaps...).Replace(`<GetScopedCredentialsResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetScopedCredentialsResult><Credentials>` +
		scopeID + scopeSecret + scopeToken + scopeExpiry(exp) + `</Credentials>` + scopeCount + scopeInfo +
		`</GetScopedCredentialsResult></GetScopedCredentialsResponse>`)
}

// scopeServer is a local STS that gives every request the same answer and
// keeps what it was sent.
type scopeServer struct {
	forms []url.Values
	auth  []string
}

func newScopeServer(t *testing.T, status int, body string) *scopeServer {
	t.Helper()
	s := &scopeServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("request body: %v", err)
		}
		s.forms = append(s.forms, r.PostForm)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "text/xml")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ENDPOINT_URL_STS", srv.URL)
	return s
}

func TestSTSScoperNarrowsTheCallersCredential(t *testing.T) {
	caller := scopeCaller()
	exp := time.Now().Add(15 * time.Minute).UTC().Truncate(time.Second)
	s := newScopeServer(t, http.StatusOK, scopeAnswer(exp))
	// The call signs with the credential it is given, whatever the server's
	// own environment holds.
	t.Setenv("AWS_ACCESS_KEY_ID", "ASIAENVIRONMENT")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "env-secret")
	t.Setenv("AWS_PROFILE", "no-such-profile")

	got, err := STSScoper{}.Scope(context.Background(), caller, "ap-southeast-1", scopePolicy, "culibox run 7")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessKeyID != "ASIASCOPED" || got.SecretAccessKey != "scoped-secret" || got.SessionToken != "scoped-token" || !got.Expiration.Equal(exp) || got.Principal != scopeARN {
		t.Errorf("credential = %+v", got)
	}
	if len(s.forms) != 1 {
		t.Fatalf("%d requests, want 1", len(s.forms))
	}
	for k, want := range map[string]string{"Action": "GetScopedCredentials", "Policy": scopePolicy, "DurationSeconds": "900",
		"ScopedSessionDescription": "culibox run 7"} {
		if v := s.forms[0].Get(k); v != want {
			t.Errorf("%s = %q, want %q", k, v, want)
		}
	}
	if !strings.Contains(s.auth[0], "Credential=ASIACALLER/") || !strings.Contains(s.auth[0], "/ap-southeast-1/sts/aws4_request") {
		t.Errorf("signed as %q", s.auth[0])
	}
}

// A host behind an inspecting proxy names its own CA in AWS_CA_BUNDLE.
func TestSTSScoperTrustsTheCABundle(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, scopeAnswer(time.Now().Add(15*time.Minute)))
	}))
	defer srv.Close()
	t.Setenv("AWS_ENDPOINT_URL_STS", srv.URL)
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	t.Setenv("AWS_CA_BUNDLE", bundle)
	scope := func() error {
		_, err := STSScoper{}.Scope(context.Background(), scopeCaller(), "ap-southeast-1", scopePolicy, "n")
		return err
	}
	if err := scope(); err == nil {
		t.Error("a missing bundle was ignored")
	}
	if err := os.WriteFile(bundle, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := scope(); err == nil {
		t.Error("a bundle without a certificate was ignored")
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(bundle, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := scope(); err != nil {
		t.Errorf("with the server's CA: %v", err)
	}
}

func TestSTSScoperRefusesBeforeSending(t *testing.T) {
	s := newScopeServer(t, http.StatusOK, scopeAnswer(time.Now().Add(15*time.Minute)))
	noToken, noExpiry := scopeCaller(), scopeCaller()
	noToken.SessionToken = ""
	noExpiry.Expiration = time.Time{}
	for _, c := range []struct {
		name           string
		caller         Creds
		region, policy string
	}{
		{"no policy", scopeCaller(), "ap-southeast-1", ""},
		{"blank policy", scopeCaller(), "ap-southeast-1", " \n"},
		{"policy too long", scopeCaller(), "ap-southeast-1", strings.Repeat("a", 2049)},
		{"policy with a character AWS does not take", scopeCaller(), "ap-southeast-1", strings.Replace(scopePolicy, "*", "\u0100", 1)},
		{"no region", scopeCaller(), "", scopePolicy},
		{"global endpoint", scopeCaller(), "aws-global", scopePolicy},
		{"caller without a token", noToken, "ap-southeast-1", scopePolicy},
		{"caller without an expiry", noExpiry, "ap-southeast-1", scopePolicy},
	} {
		got, err := STSScoper{}.Scope(context.Background(), c.caller, c.region, c.policy, "n")
		if err == nil || got != (Creds{}) {
			t.Errorf("%s: %+v, %v; want an error and no credential", c.name, got, err)
		}
		if me := (*MintError)(nil); !errors.As(err, &me) || me.Code != codeScopeInput {
			t.Errorf("%s: %v, want code %s", c.name, err, codeScopeInput)
		}
	}
	if len(s.forms) != 0 {
		t.Fatalf("%d requests were sent", len(s.forms))
	}
	// U+00FF is the last character AWS takes, and 2,048 characters the most,
	// counted in characters.
	if _, err := (STSScoper{}).Scope(context.Background(), scopeCaller(), "ap-southeast-1", strings.Repeat("ÿ", 2048), "n"); err != nil || len(s.forms) != 1 {
		t.Errorf("a policy of 2,048 characters: %v, %d requests", err, len(s.forms))
	}
}

func TestSTSScoperRefusesABadAnswer(t *testing.T) {
	caller := scopeCaller()
	short := caller // a sign-in that ends before the answer does
	short.Expiration = time.Now().Add(10 * time.Minute)
	in := func(d time.Duration) time.Time { return time.Now().Add(d) }
	good := in(15 * time.Minute)
	for _, c := range []struct {
		name, body, why string
		caller          Creds
	}{
		{"no token", scopeAnswer(good, scopeToken, ""), "without a session token", caller},
		{"no key id", scopeAnswer(good, scopeID, ""), "incomplete", caller},
		{"no secret", scopeAnswer(good, scopeSecret, ""), "incomplete", caller},
		{"no expiry", scopeAnswer(good, scopeExpiry(good), ""), "without an expiry", caller},
		{"no credentials", `<GetScopedCredentialsResponse><GetScopedCredentialsResult/></GetScopedCredentialsResponse>`, "incomplete", caller},
		{"the caller's key id", scopeAnswer(good, "ASIASCOPED", caller.AccessKeyID), "the caller's own", caller},
		{"the caller's secret", scopeAnswer(good, "scoped-secret", caller.SecretAccessKey), "the caller's own", caller},
		{"the caller's token", scopeAnswer(good, "scoped-token", caller.SessionToken), "the caller's own", caller},
		{"no policy count", scopeAnswer(good, scopeCount, ""), "no policy", caller},
		{"no policy applied", scopeAnswer(good, scopeCount, "<ScopedPoliciesCount>0</ScopedPoliciesCount>"), "no policy", caller},
		{"no session info", scopeAnswer(good, scopeInfo, ""), "whose they are", caller},
		{"no ARN", scopeAnswer(good, scopeARN, ""), "whose they are", caller},
		{"already ended", scopeAnswer(in(-time.Minute)), "already ended", caller},
		{"much longer than asked", scopeAnswer(in(21 * time.Minute)), "longer than asked", caller},
		{"expiry after the caller's", scopeAnswer(good), "after the ones", short},
	} {
		t.Run(c.name, func(t *testing.T) {
			newScopeServer(t, http.StatusOK, c.body)
			got, err := STSScoper{}.Scope(context.Background(), c.caller, "ap-southeast-1", scopePolicy, "n")
			code := codeScopeAnswer
			if c.name == "already ended" || c.name == "much longer than asked" { // or this computer's clock is wrong
				code = CodeScopeClock
			}
			var me *MintError
			if got != (Creds{}) || !errors.As(err, &me) || me.Code != code || !strings.Contains(me.Detail, c.why) {
				t.Errorf("%+v, %v; want no credential and %s: ... %s", got, err, code, c.why)
			}
			if errors.Is(err, ErrScopeNotAllowed) {
				t.Errorf("%v reads as not allowed", err)
			}
		})
	}
	// Clocks differ a little: an end some minutes past the 15 asked for is fine.
	newScopeServer(t, http.StatusOK, scopeAnswer(in(19*time.Minute)))
	if _, err := (STSScoper{}).Scope(context.Background(), caller, "ap-southeast-1", scopePolicy, "n"); err != nil {
		t.Errorf("4 minutes of clock difference: %v", err)
	}
}

// TestSTSScoperAsksTheRegionsOwnEndpoint: a local proxy that refuses every
// tunnel sees which host the call asks for, and nothing reaches AWS. The call
// runs in a child process because Go reads the proxy variables once.
func TestSTSScoperAsksTheRegionsOwnEndpoint(t *testing.T) {
	const child = "CULIBOX_TEST_SCOPE_CHILD"
	if os.Getenv(child) != "" {
		if _, err := (STSScoper{}).Scope(context.Background(), scopeCaller(), "ap-southeast-1", scopePolicy, "n"); err == nil {
			t.Fatal("the call succeeded through a proxy that refuses it")
		}
		return
	}
	var mu sync.Mutex
	var asked []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSTSScoperAsksTheRegionsOwnEndpoint$")
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k = strings.ToUpper(k); !strings.HasPrefix(k, "AWS_") && !strings.HasSuffix(k, "_PROXY") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, child+"=1", "HTTPS_PROXY="+proxy.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 {
		t.Fatal("the proxy was not asked")
	}
	for _, a := range asked {
		if a != "CONNECT sts.ap-southeast-1.amazonaws.com:443" {
			t.Errorf("asked for %q", a)
		}
	}
}

func TestSTSScoperTellsNotAllowedApart(t *testing.T) {
	for code, notAllowed := range map[string]bool{"AccessDenied": true, "AccessDeniedException": true,
		"InsufficientSessionLifetime": false, "MalformedPolicyDocument": false, "ExpiredToken": false} {
		t.Run(code, func(t *testing.T) {
			status := http.StatusBadRequest
			if notAllowed {
				status = http.StatusForbidden
			}
			newScopeServer(t, status, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>`+code+
				`</Code><Message>the reason</Message></Error><RequestId>r</RequestId></ErrorResponse>`)
			got, err := STSScoper{}.Scope(context.Background(), scopeCaller(), "ap-southeast-1", scopePolicy, "n")
			if got != (Creds{}) || errors.Is(err, ErrScopeNotAllowed) != notAllowed {
				t.Fatalf("%+v, %v; want ErrScopeNotAllowed=%v", got, err, notAllowed)
			}
			var me *MintError
			if !errors.As(err, &me) || me.Code != code || !strings.Contains(me.Detail, "the reason") {
				t.Errorf("error = %#v, want a MintError with code %s and AWS's text", err, code)
			}
		})
	}
}

func TestPrincipalStaysOnTheHost(t *testing.T) {
	c := scopeCaller()
	c.Principal = scopeARN
	w := httptest.NewRecorder()
	writeCreds(w, c)
	if b := w.Body.String(); !strings.Contains(b, c.AccessKeyID) || strings.Contains(b, "assumed-role") {
		t.Errorf("a box is sent %s", b)
	}
}

func TestErrScopeNotAllowedWords(t *testing.T) {
	const want = "AWS refused sts:GetScopedCredentials (the permission set, or a policy above it, does not allow it)"
	if got := ErrScopeNotAllowed.Error(); got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestScopeNote(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"x":                      "", // AWS takes 2 characters or more
		"culibox run 7":          "culibox run 7",
		"tên \x01 dự":            "tên ? d?",
		strings.Repeat("n", 300): strings.Repeat("n", 256),
	} {
		if got := scopeNote(in); got != want {
			t.Errorf("scopeNote(%q) = %q, want %q", in, got, want)
		}
	}
}
