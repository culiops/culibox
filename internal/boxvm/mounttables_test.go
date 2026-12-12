package boxvm

import (
	"context"
	"encoding/base64"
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

// #442: one `colima ssh` with a fixed script; the pid is formatted into it, by
// Go, as a decimal, and the paths to look up first as base64 words, as PathIDs
// passes its paths, so no byte of a path reaches the shell. The tables come back
// byte for byte, split at the marker lines, whatever colima prints around them.
func TestMountTablesRunsOneFixedScriptOverColimaSSH(t *testing.T) {
	r := &sshRunner{out: mountTablesOut(vmHostTable, vmBoxTable)}
	v := vmWith(t, r)
	r.argv, r.envs = nil, nil
	host, box, err := v.MountTables(context.Background(), 4242, awkwardPaths)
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
	words := make([]string, len(awkwardPaths))
	for i, p := range awkwardPaths {
		words[i] = base64.StdEncoding.EncodeToString([]byte(p))
	}
	want := strings.NewReplacer("@PID@", "4242", "@CAP@", "4194305", "@LIST@", strings.Join(words, " ")).Replace(mountTablesScript)
	if a[6] != want {
		t.Fatalf("script:\n%s\nwant:\n%s", a[6], want)
	}
	for _, p := range awkwardPaths {
		if strings.Contains(a[6], p) {
			t.Fatalf("script carries path %q in the clear:\n%s", p, a[6])
		}
	}
	for i, w := range listWords(t, a[6]) {
		if got, err := base64.StdEncoding.DecodeString(w); !base64Word.MatchString(w) || err != nil || string(got) != awkwardPaths[i] {
			t.Fatalf("word %d %q decodes to %q (%v), want %q", i, w, got, err, awkwardPaths[i])
		}
	}
	// The tables part is fixed text with only the pid and the cap formatted in.
	_, tables, ok := strings.Cut(a[6], "echo '"+mountTablesHostMark+"'")
	if !ok || strings.Contains(tables, "$") || strings.Count(tables, "4242") != 1 {
		t.Fatalf("the tables part must be fixed text with only the pid formatted in:\n%s", a[6])
	}
}

// #442: every path is looked up before the first marker, so before either table
// is read: on virtiofs the VM notices a guard replaced on the Mac only when its
// path is looked up (FUSE revalidation, which detaches the binds on a stale
// entry). The lookups print nothing, so no path can break the framing.
func TestMountTablesLooksThePathsUpBeforeTheTables(t *testing.T) {
	loop, tables, ok := strings.Cut(mountTablesScript, "echo '"+mountTablesHostMark+"'")
	if !ok || !strings.HasPrefix(loop, "for e in @LIST@; do\n") || !strings.HasSuffix(loop, "done >/dev/null 2>&1\n") {
		t.Fatalf("the script must open with the lookup loop, all its output dropped, before the first marker:\n%s", mountTablesScript)
	}
	if !strings.Contains(loop, "stat -- ") || strings.Contains(tables, "@LIST@") || strings.Contains(loop, "/proc/") {
		t.Fatalf("the loop looks the paths up and nothing else; the tables come after it:\n%s", mountTablesScript)
	}
}

// A path the VM could not look up as listed carries nothing to look up: one that
// is not absolute, or one with a NUL byte, which dash would drop and so look up
// another path. It is left out, not refused: the lookups only wake the VM up to
// a change, the tables are what is checked.
func TestMountTablesLeavesOutPathsThatNameNothing(t *testing.T) {
	r := &sshRunner{out: mountTablesOut(vmHostTable, vmBoxTable)}
	v := vmWith(t, r)
	r.argv = nil
	if _, _, err := v.MountTables(context.Background(), 7, []string{"/a", "rel/b", "/c\x00d", "", "/e"}); err != nil {
		t.Fatal(err)
	}
	words := listWords(t, r.argv[0][6])
	if want := []string{base64.StdEncoding.EncodeToString([]byte("/a")), base64.StdEncoding.EncodeToString([]byte("/e"))}; !slices.Equal(words, want) {
		t.Fatalf("words = %q, want %q", words, want)
	}
	r.argv = nil
	if _, _, err := v.MountTables(context.Background(), 7, nil); err != nil || !strings.HasPrefix(r.argv[0][6], "for e in ; do\n") {
		t.Fatalf("no paths: err=%v script:\n%s", err, r.argv[0][6])
	}
}

// A line the VM prints with a carriage return (a pty on the way) is read
// without it, as PathIDs reads its lines.
func TestMountTablesDropsACarriageReturnAtTheLineEnd(t *testing.T) {
	out := strings.ReplaceAll(mountTablesOut(vmHostTable, vmBoxTable), "\n", "\r\n")
	host, box, err := vmWith(t, &sshRunner{out: out}).MountTables(context.Background(), 7, nil)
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
		if _, _, err := v.MountTables(context.Background(), pid, []string{"/a"}); err == nil || len(r.argv) != 0 {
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
			host, box, err := vmWith(t, &sshRunner{out: c.out, err: c.err}).MountTables(context.Background(), 4242, []string{"/a"})
			if err == nil || host != nil || box != nil {
				t.Fatalf("must fail closed: host=%q box=%q err=%v", host, box, err)
			}
		})
	}
}
