package box

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

// A Mac has no mount table, so another device is the only sign of a mount in a
// folder. The system keeps volumes mounted in /System/Volumes.
//
// Whether this machine can run the test is decided before the scan. A scan that
// does not see the volumes walks into them and fails as too large or unreadable,
// so an error of the scan is a failure here, never a skip.
func TestScanToolFolderSeesAMacVolume(t *testing.T) {
	const dir = "/System/Volumes"
	dev := func(p string) (int32, bool) {
		fi, err := os.Lstat(p)
		if err != nil {
			return 0, false
		}
		return fi.Sys().(*syscall.Stat_t).Dev, true
	}
	top, ok := dev(dir)
	if sub, found := dev(dir + "/VM"); !ok || !found || sub == top {
		t.Skipf("no volume is mounted at %s/VM here", dir)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("%s cannot be listed here: %v", dir, err)
	}
	// The folders the scan must read: those that are not volumes.
	for _, e := range ents {
		p := dir + "/" + e.Name()
		if d, found := dev(p); !e.IsDir() || !found || d != top {
			continue
		}
		if _, err := os.ReadDir(p); err != nil {
			t.Skipf("%s cannot be listed here: %v", p, err)
		}
	}
	mounts, err := ReadHostMounts()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ScanToolFolder(dir, mounts)
	if err != nil {
		t.Fatalf("scan of %s: %v", dir, err)
	}
	if d, found := dev(got.MountPoint); !found || d == top || !strings.HasPrefix(got.MountPoint, dir+"/") {
		t.Fatalf("scan = %+v, want a volume mounted in %s", got, dir)
	}
}
