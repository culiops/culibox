package awsprobe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// SourceCallerARN reads the profile's identity through the shared config the broker's mint uses. The STS endpoint is a
// local server named by the profile's own endpoint_url: no real AWS call is made.
func TestSourceCallerARN(t *testing.T) {
	const arn = "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Dev_abc/ann"
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/xml")
		w.Write([]byte(`<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>` +
			`<Arn>` + arn + `</Arn><UserId>AROAEXAMPLE:ann</UserId><Account>123456789012</Account></GetCallerIdentityResult>` +
			`<ResponseMetadata><RequestId>x</RequestId></ResponseMetadata></GetCallerIdentityResponse>`))
	}))
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "config")
	body := "[profile p]\nregion = us-east-1\naws_access_key_id = AKIAEXAMPLEEXAMPLE1\naws_secret_access_key = fake\nendpoint_url = " + srv.URL + "\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE",
		"AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_STS", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS"} {
		t.Setenv(k, "")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := SourceCallerARN(ctx, "p", "")
	if err != nil || got != arn || hits != 1 {
		t.Fatalf("SourceCallerARN = %q, %v (hits %d)", got, err, hits)
	}
	// A profile the config does not have is an error, not a guess.
	if got, err := SourceCallerARN(ctx, "nope", ""); err == nil || got != "" {
		t.Fatalf("unknown profile: %q, %v", got, err)
	}
}
