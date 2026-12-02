//go:build linux

package box

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// statID is p's identity with its birth time, by statx(2): what a bind mount of
// p shows inside a box when follow is set (docker follows a symlink source),
// what an Lstat names when it is not.
func statID(p string, follow bool) (FileID, error) {
	flags := unix.AT_SYMLINK_NOFOLLOW
	if follow {
		flags = 0
	}
	return statxID(unix.AT_FDCWD, p, flags)
}

// The in-box stat's format, run with this host's GNU stat on a file the test
// makes and on /proc (which keeps no birth time): each line parses, the file's
// to exactly the identity statx gives it on the host, birth time to the
// nanosecond, and /proc's to an unknown birth time. The box image's stat is GNU
// coreutils too (node:24-bookworm-slim: 9.1).
func TestInBoxStatFormatParsesRealStatOutput(t *testing.T) {
	ver, err := exec.Command("/usr/bin/stat", "--version").Output()
	if err != nil || !strings.Contains(string(ver), "GNU coreutils") {
		t.Skipf("needs GNU stat at /usr/bin/stat: %v", err)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/usr/bin/stat", "-c", inBoxStatFormat, "--", file, "/proc/self/status").Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("stat printed %q, want two lines", out)
	}
	got, ok := parseIDLine(lines[0])
	want, err := statID(file, false)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || got.Dev != want.Dev || got.Ino != want.Ino || got.Birth != want.Birth {
		t.Fatalf("stat printed %q for the file: parsed %+v (%v), want statx's %+v", lines[0], got, ok, want)
	}
	t.Logf("file: %q -> %+v", lines[0], got)
	proc, ok := parseIDLine(lines[1])
	if !ok || proc.Birth != 0 {
		t.Fatalf("stat printed %q for /proc: parsed %+v (%v), want an unknown birth time", lines[1], proc, ok)
	}
	t.Logf("/proc: %q -> %+v", lines[1], proc)
}
