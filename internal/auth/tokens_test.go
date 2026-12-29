package auth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTokenStore_CreateHashesAndRevealsOnce(t *testing.T) {
	s, err := OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	plain, info, err := s.Create("macbook")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "abx_") {
		t.Fatalf("plaintext %q missing abx_ prefix", plain)
	}
	if info.Name != "macbook" || info.ID == "" {
		t.Fatalf("bad info: %+v", info)
	}
	for _, li := range s.List() {
		if strings.Contains(li.Name, plain) || li.ID == plain {
			t.Fatal("plaintext leaked into listing")
		}
	}
}

func TestTokenStore_VerifyAndRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	s, _ := OpenTokenStore(path)
	plain, info, _ := s.Create("cli")

	got, ok := s.Verify(plain)
	if !ok || got.ID != info.ID {
		t.Fatalf("verify live token: ok=%v id=%v", ok, got.ID)
	}
	if _, ok := s.Verify("abx_nonsense"); ok {
		t.Fatal("unknown token verified")
	}
	if err := s.Revoke(info.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Verify(plain); ok {
		t.Fatal("revoked token still verifies")
	}
	if err := s.Revoke("nope"); err != ErrTokenNotFound {
		t.Fatalf("revoke unknown: got %v", err)
	}
}

func TestTokenStore_PersistsHashOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	s, _ := OpenTokenStore(path)
	plain, _, _ := s.Create("x")

	reopened, err := OpenTokenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Verify(plain); !ok {
		t.Fatal("token did not survive reopen")
	}
	raw := readFile(t, path)
	if strings.Contains(raw, plain) {
		t.Fatal("plaintext token written to disk")
	}
}

// A token field this build does not know (a future scope or expiry) must not be
// dropped: ignoring it would widen the token to full access (#229 part C).
func TestOpenTokenStoreUnknownFieldRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tokens.json")
	body := `[{"id":"a","name":"n","created_at":1,"hash":"h","scope":"read"}]`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := OpenTokenStore(p)
	if !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("err = %v, want ErrNewer", err)
	}
	if !strings.Contains(err.Error(), p) {
		t.Errorf("error %q does not name %s", err, p)
	}
	if got := readFile(t, p); got != body {
		t.Errorf("tokens.json changed: %q", got)
	}
}

func TestOpenTokenStoreObjectRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tokens.json")
	const body = `{"version":2,"tokens":[]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTokenStore(p); !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("err = %v, want ErrNewer", err)
	}
	if got := readFile(t, p); got != body {
		t.Errorf("tokens.json changed: %q", got)
	}
}

func TestOpenTokenStoreTrailingDataRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tokens.json")
	const body = `[{"id":"a","name":"n","created_at":1,"hash":"h"}]x`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTokenStore(p); !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("err = %v, want ErrNewer", err)
	}
	if got := readFile(t, p); got != body {
		t.Errorf("tokens.json changed: %q", got)
	}
}

func TestOpenTokenStoreNullRecordRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tokens.json")
	const body = `[null]`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTokenStore(p); !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("err = %v, want ErrNewer", err)
	}
	if got := readFile(t, p); got != body {
		t.Errorf("tokens.json changed: %q", got)
	}
}

// openAt opens a store whose clock the test moves.
func openAt(t *testing.T, path string, o TokenOptions, now *time.Time) *TokenStore {
	t.Helper()
	s, err := OpenTokenStoreWith(path, o)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *now }
	return s
}

func TestTokenPrefix(t *testing.T) {
	s, err := OpenTokenStoreWith(filepath.Join(t.TempDir(), "status.json"), TokenOptions{Prefix: "cbs_"})
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := s.Create("link")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "cbs_") || len(plain) != len("cbs_")+28 {
		t.Fatalf("key has the wrong shape: %d characters", len(plain))
	}
	if _, ok := s.Verify(plain); !ok {
		t.Fatal("a fresh key does not verify")
	}
	d, err := OpenTokenStoreWith(filepath.Join(t.TempDir(), "tokens.json"), TokenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if plain, _, _ := d.Create("x"); !strings.HasPrefix(plain, "abx_") {
		t.Fatal("the default prefix changed")
	}
}

func TestSaveEveryHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	start := time.Unix(1_800_000_000, 0)
	now := start
	s := openAt(t, path, TokenOptions{Prefix: "cbs_", SaveEvery: time.Hour}, &now)
	plain, _, err := s.Create("link")
	if err != nil {
		t.Fatal(err)
	}
	made := readFile(t, path)
	verifyAt := func(d time.Duration) string {
		t.Helper()
		now = start.Add(d)
		if _, ok := s.Verify(plain); !ok {
			t.Fatalf("at +%s the key does not verify", d)
		}
		if got := s.List()[0].LastUsedAt; got != now.Unix() {
			t.Fatalf("at +%s last use = %d, want %d", d, got, now.Unix())
		}
		return readFile(t, path)
	}
	first := verifyAt(0)
	if first == made {
		t.Fatal("the first use was not saved")
	}
	for _, d := range []time.Duration{10 * time.Second, 59 * time.Minute} {
		if verifyAt(d) != first {
			t.Fatalf("at +%s the file was written", d)
		}
	}
	if verifyAt(61*time.Minute) == first {
		t.Fatal("after an hour the last use was not saved")
	}

	// A restart does not start the hour again, nor write at the first use.
	saved := readFile(t, path)
	s = openAt(t, path, TokenOptions{Prefix: "cbs_", SaveEvery: time.Hour}, &now)
	if verifyAt(62*time.Minute) != saved {
		t.Fatal("the first use after a restart was written within the hour")
	}
}

func TestDefaultStoreStillSavesEachSecond(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	now := time.Unix(1_800_000_000, 0)
	s := openAt(t, path, TokenOptions{}, &now)
	plain, _, _ := s.Create("cli")
	s.Verify(plain)
	first := readFile(t, path)
	s.Verify(plain)
	if readFile(t, path) != first {
		t.Fatal("two uses in one second wrote twice")
	}
	now = now.Add(time.Second)
	s.Verify(plain)
	if readFile(t, path) == first {
		t.Fatal("a use one second later was not saved")
	}
}

func TestRevokeWritesAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	now := time.Unix(1_800_000_000, 0)
	o := TokenOptions{Prefix: "cbs_", SaveEvery: time.Hour}
	s := openAt(t, path, o, &now)
	plain, info, _ := s.Create("link")
	s.Verify(plain)
	now = now.Add(10 * time.Second)
	if err := s.Revoke(info.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Verify(plain); ok {
		t.Fatal("a revoked key still verifies")
	}
	if _, ok := openAt(t, path, o, &now).Verify(plain); ok {
		t.Fatal("a revoked key verifies after a restart")
	}
}

// before runs with the id the key will have and before anything is saved; its
// error makes no key.
func TestCreateBefore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	s, err := OpenTokenStoreWith(path, TokenOptions{Prefix: "cbs_"})
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("no audit")
	if plain, _, err := s.CreateBefore("link", func(TokenInfo) error { return boom }); !errors.Is(err, boom) || plain != "" {
		t.Fatalf("err = %v, and a key was returned: %v", err, plain != "")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || len(s.List()) != 0 {
		t.Fatal("a refused key was saved")
	}
	var seen TokenInfo
	plain, info, err := s.CreateBefore("link", func(i TokenInfo) error {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Error("the file was written before the check")
		}
		seen = i
		return nil
	})
	if err != nil || seen != info || info.ID == "" {
		t.Fatalf("err %v, seen %+v, info %+v", err, seen, info)
	}
	if _, ok := s.Verify(plain); !ok {
		t.Fatal("the key does not verify")
	}
}
