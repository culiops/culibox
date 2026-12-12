//go:build linux

package boxvm

import (
	"context"
	"os"
	"testing"
)

// The script itself, run here with the host's sh and GNU head (the VM is
// Ubuntu): it prints the mount table of the shell it runs in and the one of the
// pid it was given, byte for byte, and fails for a pid that has none.
func TestMountTablesScriptReadsBothTables(t *testing.T) {
	skipWithoutGNU(t)
	v := vmWith(t, localSh{})
	host, box, err := v.MountTables(context.Background(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	// This test and the script's shell share one mount namespace, so all three
	// read the same table.
	own, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if string(host) != string(own) || string(box) != string(own) {
		t.Fatalf("tables differ from this process's own:\nhost %q\nbox  %q\nown  %q", host, box, own)
	}
	if _, _, err := v.MountTables(context.Background(), 1<<30); err == nil {
		t.Fatal("a pid with no process read as a table")
	}
}
