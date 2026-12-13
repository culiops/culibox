package secretstore

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The hook lowers the work factor of an identity wrapped after the call, and the
// suite's own init (store_test.go) has already used it.
func TestSetWorkFactorForTestLowersTheWrapFactor(t *testing.T) {
	old := scryptWorkFactor
	defer SetWorkFactorForTest(old)
	SetWorkFactorForTest(11)
	s, _, _, dir := newStore(t, true)
	if err := s.Init([]byte(goodPass), "cli"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unlock([]byte(goodPass), time.Hour, "cli"); err != nil {
		t.Fatal(err)
	}
	if got := scryptLogN(t, filepath.Join(dir, "store", "identity.age")); got != 11 {
		t.Fatalf("scrypt logN %d, want 11", got)
	}
}

// goForProbe finds the go command of the toolchain running this test first (the
// PATH one can be older, and behind go.mod), then the PATH one. A missing go is a
// failure, not a skip: a skipped pin would let the guard rot unseen.
func goForProbe(t *testing.T) string {
	t.Helper()
	if p := filepath.Join(runtime.GOROOT(), "bin", "go"); fileExists(p) {
		return p
	}
	p, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go command under GOROOT or on PATH: %v", err)
	}
	return p
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// A release binary must never lower the factor. The probe is an ordinary
// (non-test) program that calls the hook; it has to die with the refusal.
func TestWorkFactorHookRefusesOutsideATestBinary(t *testing.T) {
	goBin := goForProbe(t)
	bin := filepath.Join(t.TempDir(), "probe")
	if out, err := exec.CommandContext(t.Context(), goBin, "build", "-o", bin, "./testdata/workfactorprobe").CombinedOutput(); err != nil {
		t.Fatalf("build probe: %v\n%s", err, out)
	}
	out, err := exec.CommandContext(t.Context(), bin).CombinedOutput()
	if err == nil {
		t.Fatalf("hook ran in a non-test binary; output: %s", out)
	}
	if !strings.Contains(string(out), "SetWorkFactorForTest called outside a test binary") {
		t.Fatalf("probe died for another reason:\n%s", out)
	}
	if strings.Contains(string(out), "hook accepted") {
		t.Fatalf("hook accepted: %s", out)
	}
}
