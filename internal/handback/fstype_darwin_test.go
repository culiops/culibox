package handback

import "testing"

// The names statfs reports for the filesystems that can give every file the
// exec bit, and for some that keep real modes.
func TestForcesExecType(t *testing.T) {
	for _, name := range []string{"msdos", "exfat", "ntfs", "smbfs", "macfuse", "osxfuse"} {
		if !forcesExecType(name) {
			t.Errorf("%s is not on the list", name)
		}
	}
	for _, name := range []string{"apfs", "hfs", "nfs", "devfs", ""} {
		if forcesExecType(name) {
			t.Errorf("%q is on the list", name)
		}
	}
}
