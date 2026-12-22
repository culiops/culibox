package box

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

// A Mac has no mount table, so another device is the only sign of a mount in a
// folder. The system keeps volumes mounted in /System/Volumes.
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
	mounts, err := ReadHostMounts()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ScanToolFolder(dir, mounts)
	if err != nil {
		t.Skipf("%s cannot be walked here: %v", dir, err)
	}
	if d, found := dev(got.MountPoint); !found || d == top || !strings.HasPrefix(got.MountPoint, dir+"/") {
		t.Fatalf("scan = %+v, want a volume mounted in %s", got, dir)
	}
}
