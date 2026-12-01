package desk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
)

// realHome makes a home directory that is its own real path.
func realHome(t *testing.T) string {
	t.Helper()
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h = filepath.Join(h, "home")
	if err := os.Mkdir(h, 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

// wantHashOfD is the first 8 hex of sha256("/d"): printf %s /d | sha256sum.
const wantHashOfD = "4823e769"

func TestDefaultPath(t *testing.T) {
	h := "/home/u"
	if got := DefaultPath(h, "/d", true); got != h+"/culibox" {
		t.Fatalf("default instance = %q", got)
	}
	if got, want := DefaultPath(h, "/d", false), h+"/culibox-"+wantHashOfD; got != want {
		t.Fatalf("other instance = %q, want %q", got, want)
	}
	// The data dir is cleaned first: two spellings of one dir share a Desk.
	if DefaultPath(h, "/d/", false) != DefaultPath(h, "/d", false) {
		t.Fatal("a trailing slash changed the Desk path")
	}
	if DefaultPath(h, "/e", false) == DefaultPath(h, "/d", false) {
		t.Fatal("two data dirs share a Desk path")
	}
}

func TestValidateRefusals(t *testing.T) {
	h := realHome(t)
	data := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", h)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(h, "link")); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path, dataDir string
	}{
		{"home itself", h, data},
		{"ancestor of home", filepath.Dir(h), data},
		{"relative", "culibox", data},
		{"not clean", h + "/a/../culibox", data},
		{"under the data dir", filepath.Join(data, "desk"), data},
		{"the data dir itself", data, data},
		{"data dir under the path", filepath.Join(h, "culibox"), filepath.Join(h, "culibox", "data")},
		{"symlink component below home", filepath.Join(h, "link", "desk"), data},
		{"symlink as the folder", filepath.Join(h, "link"), data},
		{"filesystem root", "/", data},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(c.path, h, c.dataDir, nil)
			if err == nil {
				t.Fatalf("Validate(%q) accepted it", c.path)
			}
			msg := err.Error()
			if !strings.HasSuffix(msg, ".") || !strings.Contains(msg, "Desk") {
				t.Fatalf("error is not a full sentence about Desk: %q", msg)
			}
		})
	}
}

func TestValidateAcceptsHomeReachedThroughSymlink(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(tmp, "real")
	if err := os.MkdirAll(filepath.Join(real, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, "link", "home")
	t.Setenv("HOME", home)
	data := filepath.Join(tmp, "data")
	if err := Validate(filepath.Join(home, "culibox"), home, data, nil); err != nil {
		t.Fatalf("a Desk under a home reached through a symlink was refused: %v", err)
	}
	// The same folder spelled through the resolved home is fine too.
	if err := Validate(filepath.Join(real, "home", "culibox"), home, data, nil); err != nil {
		t.Fatalf("resolved spelling refused: %v", err)
	}
}

func TestValidateHonoursProtected(t *testing.T) {
	h := realHome(t)
	t.Setenv("HOME", h)
	prot := []box.ProtectedDir{{Path: filepath.Join(h, "secrets"), What: "a secrets folder", Why: "holds secrets", Inside: true}}
	if err := Validate(filepath.Join(h, "secrets", "desk"), h, filepath.Join(t.TempDir(), "d"), prot); err == nil {
		t.Fatal("a path inside a protected folder was accepted")
	}
}
