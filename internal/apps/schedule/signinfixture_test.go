package schedule

import (
	"crypto/sha1"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// hostSSO points HOME and the AWS config at a temp dir (nothing reads the real
// ~/.aws) with an IAM Identity Center session profile "dev" whose cached token
// is expired and cannot be refreshed, a profile "role" that assumes a role
// through it, and a connection source profile name for each.
func hostSSO(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(home, "none-credentials"))
	cfg := filepath.Join(home, "aws-config")
	text := "[profile dev]\nsso_session = corp\nsso_account_id = 111111111111\nsso_role_name = R\nregion = us-east-1\n" +
		"[sso-session corp]\nsso_start_url = https://corp.awsapps.com/start\nsso_region = us-east-1\n" +
		"[profile role]\nrole_arn = arn:aws:iam::123456789012:role/R\nsource_profile = dev\n"
	if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	dir := filepath.Join(home, ".aws", "sso", "cache")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum([]byte("corp"))
	body := `{"accessToken":"x","expiresAt":"` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `"}`
	if err := os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
