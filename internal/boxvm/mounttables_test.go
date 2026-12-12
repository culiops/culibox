package boxvm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	vmHostTable = "22 1 252:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw\n" +
		"40 22 0:40 / /Users/u rw,relatime shared:20 - virtiofs mount0 rw\n"
	vmBoxTable = "600 500 0:60 / / rw,relatime master:1 - overlay overlay rw\n" +
		"602 600 252:1 /var/lib/docker/containers/0123/hostname /etc/hostname rw - ext4 /dev/vda1 rw\n" +
		"610 600 0:40 /proj /Users/u/proj rw,relatime - virtiofs mount0 rw\n"
)

// mountTablesOut is what the script prints for the two tables, around chatter.
func mountTablesOut(host, box string) string {
	return "colima: some chatter\n" + mountTablesHostMark + "\n" + host + mountTablesBoxMark + "\n" + box + mountTablesEndMark + "\n"
}

// #442: one `colima ssh` with a fixed script; the pid is the only thing
// formatted into it, by Go, as a decimal. The tables come back byte for byte,
// split at the marker lines, whatever colima prints around them.
func TestMountTablesRunsOneFixedScriptOverColimaSSH(t *testing.T) {
	r := &sshRunner{out: mountTablesOut(vmHostTable, vmBoxTable)}
	v := vmWith(t, r)
	r.argv, r.envs = nil, nil
	host, box, err := v.MountTables(context.Background(), 4242)
	if err != nil {
		t.Fatal(err)
	}
	if string(host) != vmHostTable || string(box) != vmBoxTable {
		t.Fatalf("tables:\nhost %q\nbox  %q", host, box)
	}
	if len(r.argv) != 1 {
		t.Fatalf("want exactly one VM exec, got %d: %q", len(r.argv), r.argv)
	}
	a := r.argv[0]
	if len(a) != 7 || !slices.Equal(a[:6], []string{"ssh", "--profile", "agent-box", "--", "sh", "-c"}) {
		t.Fatalf("argv = %q, want ssh --profile agent-box -- sh -c <one script>", a)
	}
	if !slices.Equal(r.envs[0], v.env()) {
		t.Fatalf("ssh env = %v, want the pinned env", r.envs[0])
	}
	want := strings.NewReplacer("@PID@", "4242", "@CAP@", "4194305").Replace(mountTablesScript)
	if a[6] != want {
		t.Fatalf("script:\n%s\nwant:\n%s", a[6], want)
	}
	if strings.Contains(mountTablesScript, "$") || strings.Count(a[6], "4242") != 1 {
		t.Fatalf("the script must be fixed text with only the pid formatted in:\n%s", a[6])
	}
}

// A line the VM prints with a carriage return (a pty on the way) is read
// without it, as PathIDs reads its lines.
func TestMountTablesDropsACarriageReturnAtTheLineEnd(t *testing.T) {
	out := strings.ReplaceAll(mountTablesOut(vmHostTable, vmBoxTable), "\n", "\r\n")
	host, box, err := vmWith(t, &sshRunner{out: out}).MountTables(context.Background(), 7)
	if err != nil || string(host) != vmHostTable || string(box) != vmBoxTable {
		t.Fatalf("tables %q %q, %v", host, box, err)
	}
}

// A pid that is not above 0 is refused before anything runs in the VM.
func TestMountTablesRefusesABadPid(t *testing.T) {
	for _, pid := range []int{0, -1} {
		r := &sshRunner{out: mountTablesOut(vmHostTable, vmBoxTable)}
		v := vmWith(t, r)
		r.argv = nil
		if _, _, err := v.MountTables(context.Background(), pid); err == nil || len(r.argv) != 0 {
			t.Fatalf("pid %d: err=%v calls=%q, want a refusal and no VM exec", pid, err, r.argv)
		}
	}
}

// Anything but the three markers, once each and in order, is no answer: the
// tables are not guessed from part of one.
func TestMountTablesFailsClosed(t *testing.T) {
	for name, c := range map[string]struct {
		out string
		err error
	}{
		"exec error":                {out: "head: cannot open '/proc/4242/mountinfo'\n", err: errors.New("colima ssh: exit status 1")},
		"no output":                 {out: ""},
		"no end marker":             {out: strings.TrimSuffix(mountTablesOut(vmHostTable, vmBoxTable), mountTablesEndMark+"\n")},
		"no box marker":             {out: mountTablesHostMark + "\n" + vmHostTable + vmBoxTable + mountTablesEndMark + "\n"},
		"no host marker":            {out: vmHostTable + mountTablesBoxMark + "\n" + vmBoxTable + mountTablesEndMark + "\n"},
		"markers out of order":      {out: mountTablesBoxMark + "\n" + vmBoxTable + mountTablesHostMark + "\n" + vmHostTable + mountTablesEndMark + "\n"},
		"a marker twice":            {out: mountTablesOut(vmHostTable, vmBoxTable) + mountTablesBoxMark + "\n"},
		"marker mid-line":           {out: mountTablesHostMark + "\n" + strings.TrimSuffix(vmHostTable, "\n") + mountTablesBoxMark + "\n" + vmBoxTable + mountTablesEndMark + "\n"},
		"host section over the cap": {out: mountTablesOut(strings.Repeat("x", mountTableCap+1)+"\n", vmBoxTable)},
		"box section over the cap":  {out: mountTablesOut(vmHostTable, strings.Repeat("x", mountTableCap+1)+"\n")},
	} {
		t.Run(name, func(t *testing.T) {
			host, box, err := vmWith(t, &sshRunner{out: c.out, err: c.err}).MountTables(context.Background(), 4242)
			if err == nil || host != nil || box != nil {
				t.Fatalf("must fail closed: host=%q box=%q err=%v", host, box, err)
			}
		})
	}
}
