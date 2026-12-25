package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awshost"
)

// E5 fix round 1, Important 2 (the reviewer's probe): the SDK's shared-config
// loader ignores its context, so a FIFO as the AWS config file hung every
// reader of a profile (the apps scheduler's gate, under its lock, among them).
// Each reader now answers at once, with an error.
func TestProfileReadersDoNotBlockOnAFIFO(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "config")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	t.Cleanup(func() { // release a reader a regression left blocked
		for i := 0; i < 8; i++ {
			if f, err := os.OpenFile(pipe, os.O_RDWR, 0); err == nil {
				f.Close()
			}
		}
	})
	t.Setenv("AWS_CONFIG_FILE", pipe)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "none"))
	for name, read := range map[string]func(ctx context.Context) error{
		"SSOIdentityOf": func(ctx context.Context) error { _, err := SSOIdentityOf(ctx, "x"); return err },
		"SSOAccountOf":  func(ctx context.Context) error { _, err := SSOAccountOf(ctx, "x"); return err },
		"SourceKey":     func(ctx context.Context) error { _, err := STSMinter{}.SourceKey(ctx, "x"); return err },
		"SignInOf": func(ctx context.Context) error {
			if s := SignInOf(ctx, "x", time.Now()); s.State != SignInUnknown {
				t.Errorf("SignInOf state %q, want unknown", s.State)
			}
			return nil
		},
		"RenewSSO": func(ctx context.Context) error { return RenewSSO(ctx, "x") },
	} {
		done := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			done <- read(ctx)
		}()
		select {
		case err := <-done:
			if name != "SignInOf" && !errors.Is(err, awshost.ErrNotRegular) {
				t.Errorf("%s: %v; want ErrNotRegular for a FIFO config", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s is blocked on a FIFO config file", name)
		}
	}
}
