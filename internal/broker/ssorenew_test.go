package broker

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
)

// fakeOIDC is the OIDC client of the renew tests: no network.
type fakeOIDC struct {
	calls   int
	region  string
	grant   string
	refresh string // the refresh token as sent (the SDK reuses the input's memory)
	err     error
}

func (f *fakeOIDC) CreateToken(_ context.Context, in *ssooidc.CreateTokenInput, _ ...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error) {
	f.calls++
	f.grant, f.refresh = aws.ToString(in.GrantType), aws.ToString(in.RefreshToken)
	if f.err != nil {
		return nil, f.err
	}
	return &ssooidc.CreateTokenOutput{AccessToken: aws.String("NEW-ACCESS"), RefreshToken: aws.String("NEW-REFRESH"), ExpiresIn: 8 * 3600}, nil
}

func (f *fakeOIDC) client(region string) ssocreds.CreateTokenAPIClient {
	f.region = region
	return f
}

// An expired session sign-in with refresh material is refreshed through the
// OIDC client, and the cache the SDK reads is rewritten: SignInOf then says
// signed in. No AWS call is made (the client is a fake).
func TestRenewSSORefreshesTheCache(t *testing.T) {
	dir := ssoFixture(t, cfgSession)
	past := time.Now().Add(-time.Hour)
	putToken(t, dir, "corp", tokenJSON(past, refreshable))
	f := &fakeOIDC{}
	if err := renewSSO(context.Background(), "dev", f.client); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if f.calls != 1 || f.region != "us-east-1" || f.grant != "refresh_token" || f.refresh != "SECRET-REFRESH" {
		t.Fatalf("calls=%d region=%q grant=%q refresh=%q", f.calls, f.region, f.grant, f.refresh)
	}
	got := SignInOf(context.Background(), "dev", time.Now())
	if got.State != SignedIn || time.Until(got.Until) < 7*time.Hour {
		t.Fatalf("after renew: %v; want signed in for about 8 hours", got)
	}
	// A token that is still good is left alone.
	if err := renewSSO(context.Background(), "dev", f.client); err != nil || f.calls != 1 {
		t.Fatalf("second renew: err=%v calls=%d; a good token needs no call", err, f.calls)
	}
}

func TestRenewSSOFailures(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	t.Run("the refresh is refused", func(t *testing.T) {
		dir := ssoFixture(t, cfgSession)
		putToken(t, dir, "corp", tokenJSON(past, refreshable))
		f := &fakeOIDC{err: errors.New("invalid_grant")}
		err := renewSSO(context.Background(), "dev", f.client)
		if err == nil {
			t.Fatal("a refused refresh is success")
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("the error carries a secret: %v", err)
		}
	})
	t.Run("no refresh material", func(t *testing.T) {
		dir := ssoFixture(t, cfgSession)
		putToken(t, dir, "corp", tokenJSON(past, ""))
		f := &fakeOIDC{}
		if err := renewSSO(context.Background(), "dev", f.client); err == nil || f.calls != 0 {
			t.Fatalf("err=%v calls=%d", err, f.calls)
		}
	})
	t.Run("legacy profile (no sso_session) cannot be renewed", func(t *testing.T) {
		dir := ssoFixture(t, cfgLegacy)
		putToken(t, dir, "https://old.awsapps.com/start", tokenJSON(past, refreshable))
		f := &fakeOIDC{}
		if err := renewSSO(context.Background(), "old", f.client); err == nil || f.calls != 0 {
			t.Fatalf("err=%v calls=%d", err, f.calls)
		}
	})
	t.Run("no such profile and no token file", func(t *testing.T) {
		ssoFixture(t, cfgSession)
		f := &fakeOIDC{}
		if renewSSO(context.Background(), "nope", f.client) == nil || renewSSO(context.Background(), "dev", f.client) == nil || f.calls != 0 {
			t.Fatalf("calls=%d", f.calls)
		}
	})
}

// A profile that assumes a role through an SSO one renews the SSO one's
// session, as SignInOf judges it.
func TestRenewSSOFollowsTheSourceProfile(t *testing.T) {
	cfg := cfgSession + "[profile role]\nrole_arn = arn:aws:iam::123456789012:role/R\nsource_profile = dev\n"
	dir := ssoFixture(t, cfg)
	putToken(t, dir, "corp", tokenJSON(time.Now().Add(-time.Hour), refreshable))
	f := &fakeOIDC{}
	if err := renewSSO(context.Background(), "role", f.client); err != nil || f.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, f.calls)
	}
}

// The SDK reads the cache with os.ReadFile, which blocks on a FIFO for ever and
// ignores the context; the scheduler's loop (and its Stop) would hang behind
// it. The cache path is checked first: only a regular file, never a link.
//
// The refusal says what was found there (E4 review: "not a regular file"
// read oddly for a link).
func TestRenewSSORefusesANonRegularCache(t *testing.T) {
	words := map[string]string{
		"fifo":      "the token cache is a pipe, not a file",
		"symlink":   "the token cache is a link, not a file",
		"directory": "the token cache is a folder, not a file",
	}
	for name, plant := range map[string]func(t *testing.T, path string){
		"fifo": func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, path string) {
			real := filepath.Join(filepath.Dir(path), "real.json")
			if err := os.WriteFile(real, []byte(tokenJSON(time.Now().Add(-time.Hour), refreshable)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, path); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := ssoFixture(t, cfgSession)
			plant(t, cachePath(dir, "corp"))
			f := &fakeOIDC{}
			done := make(chan error, 1)
			go func() { done <- renewSSO(context.Background(), "dev", f.client) }()
			select {
			case err := <-done:
				if err == nil || f.calls != 0 {
					t.Fatalf("err=%v calls=%d; want a refusal and no call", err, f.calls)
				}
				if !strings.Contains(err.Error(), words[name]) {
					t.Fatalf("err=%v; want it to say %q", err, words[name])
				}
			case <-time.After(3 * time.Second):
				t.Fatal("renew hung on the cache path")
			}
		})
	}
}

// No cache file at all: the person has not signed in, said plainly.
func TestRenewSSOWithNoCacheSaysSo(t *testing.T) {
	ssoFixture(t, cfgSession)
	f := &fakeOIDC{}
	err := renewSSO(context.Background(), "dev", f.client)
	if err == nil || f.calls != 0 || !strings.Contains(err.Error(), "there is no token cache") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err=%v calls=%d; want \"there is no token cache\" wrapping ErrNotExist", err, f.calls)
	}
}
