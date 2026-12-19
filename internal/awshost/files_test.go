package awshost

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fifo makes a FIFO at path and releases, at cleanup, a reader a regression
// left blocked on it.
func fifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	t.Cleanup(func() {
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			f.Close()
		}
	})
}

type checked struct {
	cfgs, creds []string
	err         error
}

// checkedWithin runs CheckedSharedFiles and fails the test if it does not
// return within 3 s (it opened a FIFO).
func checkedWithin(t *testing.T) checked {
	t.Helper()
	done := make(chan checked, 1)
	go func() { c, k, err := CheckedSharedFiles(); done <- checked{c, k, err} }()
	select {
	case r := <-done:
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("CheckedSharedFiles is blocked: it opened a FIFO")
		return checked{}
	}
}

// E5 fix round 1, Important 2: the SDK's shared-config loader opens the files
// with a plain open(2) and ignores its context, so a FIFO there hangs every
// caller (the apps scheduler's gate among them). CheckedSharedFiles hands it
// only paths it opened without blocking and found to be regular files of a
// bounded size; anything else is an error, never a hang.
func TestCheckedSharedFilesRefusesAFIFO(t *testing.T) {
	for _, which := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		for _, viaLink := range []bool{false, true} {
			name := which
			if viaLink {
				name += " via a symlink"
			}
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				pipe := filepath.Join(dir, "pipe")
				fifo(t, pipe)
				path := pipe
				if viaLink {
					path = filepath.Join(dir, "link")
					if err := os.Symlink(pipe, path); err != nil {
						t.Fatal(err)
					}
				}
				other := filepath.Join(dir, "other")
				if err := os.WriteFile(other, []byte("[default]\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("AWS_CONFIG_FILE", other)
				t.Setenv("AWS_SHARED_CREDENTIALS_FILE", other)
				t.Setenv(which, path)
				r := checkedWithin(t)
				if !errors.Is(r.err, ErrNotRegular) || r.cfgs != nil || r.creds != nil {
					t.Fatalf("got %v %v, %v; want ErrNotRegular", r.cfgs, r.creds, r.err)
				}
			})
		}
	}
}

// A file over the cap is refused; one at the cap is read.
func TestCheckedSharedFilesCapsTheSize(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	creds := filepath.Join(dir, "credentials")
	if err := os.WriteFile(creds, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", creds)
	if err := os.WriteFile(cfg, make([]byte, maxConfigBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkedWithin(t); r.err != nil || len(r.cfgs) != 1 || r.cfgs[0] != cfg {
		t.Fatalf("at the cap: %v %v", r.cfgs, r.err)
	}
	if err := os.WriteFile(cfg, make([]byte, maxConfigBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkedWithin(t); !errors.Is(r.err, ErrTooBig) || r.cfgs != nil {
		t.Fatalf("over the cap: %v %v; want ErrTooBig", r.cfgs, r.err)
	}
}

// A missing file is left out, as the SDK skips one; the lists are never nil,
// so the SDK adds no default path that was not checked. With the variables
// unset the checked paths are the SDK's defaults under the home folder.
func TestCheckedSharedFilesDefaultsAndMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_CONFIG_FILE", "")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "")
	r := checkedWithin(t)
	if r.err != nil || r.cfgs == nil || r.creds == nil || len(r.cfgs) != 0 || len(r.creds) != 0 {
		t.Fatalf("no files: %#v %#v, %v; want two empty, non-nil lists", r.cfgs, r.creds, r.err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, ".aws", "config")
	if err := os.WriteFile(cfg, []byte("[default]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = checkedWithin(t)
	if r.err != nil || len(r.cfgs) != 1 || r.cfgs[0] != cfg || len(r.creds) != 0 {
		t.Fatalf("default config: %v %v, %v", r.cfgs, r.creds, r.err)
	}
	fifo(t, filepath.Join(home, ".aws", "credentials"))
	if r := checkedWithin(t); !errors.Is(r.err, ErrNotRegular) {
		t.Fatalf("default credentials a FIFO: %v", r.err)
	}
}

// E5 re-review: a file the host user cannot open (EACCES: a root-owned
// ~/.aws/credentials, say) is left out, as the SDK's loader skips any file it
// cannot open, so the rest still resolves. Only a file that is not regular or
// is too big stays an error.
func TestCheckedSharedFilesSkipsAnUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a file with no permission")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config")
	creds := filepath.Join(dir, "credentials")
	if err := os.WriteFile(cfg, []byte("[default]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(creds, []byte("[default]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(creds, 0); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", creds)
	r := checkedWithin(t)
	if r.err != nil || len(r.cfgs) != 1 || r.cfgs[0] != cfg || r.creds == nil || len(r.creds) != 0 {
		t.Fatalf("an unreadable credentials file: %#v %#v, %v; want the config, no credentials, no error", r.cfgs, r.creds, r.err)
	}
	// The other way round: an unreadable config is left out too.
	if err := os.Chmod(creds, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg, 0); err != nil {
		t.Fatal(err)
	}
	if r := checkedWithin(t); r.err != nil || len(r.cfgs) != 0 || r.cfgs == nil || len(r.creds) != 1 {
		t.Fatalf("an unreadable config file: %#v %#v, %v", r.cfgs, r.creds, r.err)
	}
}
