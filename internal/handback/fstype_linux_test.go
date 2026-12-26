package handback

import (
	"os"
	"testing"
)

// The magic numbers statfs reports for the filesystems that can give every file
// the exec bit, and for some that keep real modes.
func TestForcesExecType(t *testing.T) {
	for name, magic := range map[string]uint32{
		"ntfs": 0x5346544e, "ntfs3": 0x7366746e, "exfat": 0x2011bab0, "vfat and msdos": 0x4d44,
		"smbfs": 0x517b, "cifs": 0xff534d42, "smb2": 0xfe534d42,
		"9p, a Windows drive under WSL": 0x01021997, "fuse, ntfs-3g": 0x65735546,
	} {
		if !forcesExecType(magic) {
			t.Errorf("%s (%#x) is not on the list", name, magic)
		}
	}
	for name, magic := range map[string]uint32{
		"ext4": 0xef53, "btrfs": 0x9123683e, "xfs": 0x58465342, "tmpfs": 0x01021994,
		"overlay": 0x794c7630, "nfs": 0x6969, "zfs": 0x2fc12fc1, "virtiofs": 0x6a656a63, "none": 0,
	} {
		if forcesExecType(magic) {
			t.Errorf("%s (%#x) is on the list", name, magic)
		}
	}
}

// The real lookup on the disk the tests write to.
func TestExecForcingFSOnAnOrdinaryDisk(t *testing.T) {
	f, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if execForcingFS(f) {
		t.Skip("the temporary folder is itself on a listed filesystem")
	}
}
