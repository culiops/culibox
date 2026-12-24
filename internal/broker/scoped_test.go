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
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const scopePolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"ce:GetCostAndUsage","Resource":"*"}]}`

// scopeCaller is a sign-in's own credential, good for some hours.
func scopeCaller() Creds {
	return Creds{AccessKeyID: "ASIACALLER", SecretAccessKey: "caller-secret", SessionToken: "caller-token",
		Expiration: time.Now().Add(4 * time.Hour).UTC().Truncate(time.Second)}
}

func scopeAnswer(id, secret, token, expiration string) string {
	return `<GetScopedCredentialsResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetScopedCredentialsResult><Credentials>` +
		id + secret + token + expiration + `</Credentials></GetScopedCredentialsResult></GetScopedCredentialsResponse>`
}

const (
	scopeID     = "<AccessKeyId>ASIASCOPED</AccessKeyId>"
	scopeSecret = "<SecretAccessKey>scoped-secret</SecretAccessKey>"
	scopeToken  = "<SessionToken>scoped-token</SessionToken>"
)

func scopeExpiry(at time.Time) string {
	return "<Expiration>" + at.UTC().Format(time.RFC3339) + "</Expiration>"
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
	s := newScopeServer(t, http.StatusOK, scopeAnswer(scopeID, scopeSecret, scopeToken, scopeExpiry(exp)))
	// The call signs with the credential it is given, whatever the server's
	// own environment holds.
	t.Setenv("AWS_ACCESS_KEY_ID", "ASIAENVIRONMENT")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "env-secret")
	t.Setenv("AWS_PROFILE", "no-such-profile")

	got, err := STSScoper{}.Scope(context.Background(), caller, "ap-southeast-1", scopePolicy, "culibox run 7")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessKeyID != "ASIASCOPED" || got.SecretAccessKey != "scoped-secret" || got.SessionToken != "scoped-token" || !got.Expiration.Equal(exp) {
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
		fmt.Fprint(w, scopeAnswer(scopeID, scopeSecret, scopeToken, scopeExpiry(time.Now().Add(15*time.Minute))))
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
	s := newScopeServer(t, http.StatusOK, scopeAnswer(scopeID, scopeSecret, scopeToken, scopeExpiry(time.Now().Add(time.Minute))))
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
		{"no region", scopeCaller(), "", scopePolicy},
		{"global endpoint", scopeCaller(), "aws-global", scopePolicy},
		{"caller without a token", noToken, "ap-southeast-1", scopePolicy},
		{"caller without an expiry", noExpiry, "ap-southeast-1", scopePolicy},
	} {
		got, err := STSScoper{}.Scope(context.Background(), c.caller, c.region, c.policy, "n")
		if err == nil || got != (Creds{}) {
			t.Errorf("%s: %+v, %v; want an error and no credential", c.name, got, err)
		}
	}
	if len(s.forms) != 0 {
		t.Fatalf("%d requests were sent", len(s.forms))
	}
	// 2,048 characters is the most AWS takes, counted in characters.
	if _, err := (STSScoper{}).Scope(context.Background(), scopeCaller(), "ap-southeast-1", strings.Repeat("é", 2048), "n"); err != nil || len(s.forms) != 1 {
		t.Errorf("a policy of 2,048 characters: %v, %d requests", err, len(s.forms))
	}
}

func TestSTSScoperRefusesABadAnswer(t *testing.T) {
	caller := scopeCaller()
	ok := scopeExpiry(time.Now().Add(15 * time.Minute))
	for name, body := range map[string]string{
		"no token":                  scopeAnswer(scopeID, scopeSecret, "", ok),
		"no key id":                 scopeAnswer("", scopeSecret, scopeToken, ok),
		"no secret":                 scopeAnswer(scopeID, "", scopeToken, ok),
		"no expiry":                 scopeAnswer(scopeID, scopeSecret, scopeToken, ""),
		"expiry after the caller's": scopeAnswer(scopeID, scopeSecret, scopeToken, scopeExpiry(caller.Expiration.Add(time.Second))),
		"no credentials":            `<GetScopedCredentialsResponse><GetScopedCredentialsResult/></GetScopedCredentialsResponse>`,
	} {
		t.Run(name, func(t *testing.T) {
			newScopeServer(t, http.StatusOK, body)
			got, err := STSScoper{}.Scope(context.Background(), caller, "ap-southeast-1", scopePolicy, "n")
			if err == nil || got != (Creds{}) {
				t.Errorf("%+v, %v; want an error and no credential", got, err)
			}
			if errors.Is(err, ErrScopeNotAllowed) {
				t.Errorf("%v reads as not allowed", err)
			}
		})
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
