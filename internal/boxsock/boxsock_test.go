package boxsock

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shortRoot is a state root short enough for a socket path (t.TempDir carries
// the test's name).
func shortRoot(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "bs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestListenSaysWhoAsked(t *testing.T) {
	root := shortRoot(t)
	_, _, err := Listen("egress", root, "egress/b/"+strings.Repeat("0", 16), "s", 10)
	if err == nil || !strings.HasPrefix(err.Error(), "egress: the socket path ") || !strings.Contains(err.Error(), "Use a shorter data directory") {
		t.Fatalf("err = %v, want the asker, the path and the remedy", err)
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("a refused path left %v behind", ents)
	}
}

func TestListenIsOwnerOnlyAndReplacesAStaleSocket(t *testing.T) {
	root := shortRoot(t)
	const rel = "egress/b/0123456789ab"
	first, dir, err := Listen("egress", root, rel, "s", MaxPath)
	if err != nil {
		t.Fatal(err)
	}
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	first.Close() // a crash leaves the file
	l, _, err := Listen("egress", root, rel, "s", MaxPath)
	if err != nil {
		t.Fatalf("a stale socket is not replaced: %v", err)
	}
	defer l.Close()
	if dir != filepath.Join(root, rel) {
		t.Fatalf("dir = %s", dir)
	}
	for p, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(root, "egress/b"): 0o700, filepath.Join(dir, "s"): 0o600} {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, %v, want %v", p, fi.Mode().Perm(), err, want)
		}
	}
}

func TestListenRefusesAPlantedLink(t *testing.T) {
	root, other := shortRoot(t), shortRoot(t)
	if err := os.Symlink(other, filepath.Join(root, "egress")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Listen("egress", root, "egress/b/0123456789ab", "s", MaxPath); err == nil {
		t.Fatal("a folder that is a link was used")
	}
	if ents, _ := os.ReadDir(other); len(ents) != 0 {
		t.Fatalf("something was written through the link: %v", ents)
	}
}

func TestDirNameTakesOnlyBoxNames(t *testing.T) {
	for name, want := range map[string]string{
		"ab-step-0123456789abcdef": "0123456789abcdef",
		"ab-step-../../etc/passwd": "", "": "", "x": "", "../0123456789ab": "",
	} {
		if got := DirName(name); got != want {
			t.Errorf("DirName(%q) = %q, want %q", name, got, want)
		}
	}
}
