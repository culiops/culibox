package boxvm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// The marker lines around the two tables MountTables reads. A mount table line
// always starts with a digit (the mount id), so no line of a table is a marker.
const (
	mountTablesHostMark = "culibox-mounttable host"
	mountTablesBoxMark  = "culibox-mounttable box"
	mountTablesEndMark  = "culibox-mounttable end"
)

// mountTableCap is the largest table MountTables returns, in bytes: the cap
// the box package's parser applies (box.maxMountTable), 4 MiB. head prints one
// byte more, so a bigger table is seen as one and refused, never read whole.
const mountTableCap = 4 << 20

// mountTablesScript runs in the VM, under `sh -c` (Ubuntu's dash and GNU
// coreutils). It is fixed text: @PID@ becomes a decimal above 0 and @CAP@ the
// cap plus one, both formatted by Go, and @LIST@ the space-separated base64 of
// the paths to look up first, as in pathIDsScript (base64's alphabet is inert to
// every shell; the "x" appended and stripped keeps a newline a path ends in).
// Nothing else is put in.
//
// First it looks each path up (stat, which does not follow a symlink leaf, the
// answer dropped), with every byte the loop prints, on either output, sent to
// /dev/null, so no path can add a line to the answer. On virtiofs the VM learns
// that a path was replaced on the Mac only when something looks it up: FUSE
// revalidates the entry and, for a stale one, detaches the binds made on it.
// The in-box stat this check replaced was such a lookup. Without one a guard
// replaced on the Mac still shows its bind in the box's table until the agent's
// next touch detaches it, and the box would pass with a guard it no longer
// holds read-only. A path that is gone is a lookup too: stat failing with "No
// such file or directory" or "Not a directory" (in the C locale; the message
// ends with it) goes on. Any other failure (a folder the agent made
// unsearchable stops the lookup above the guard) ends the script with a
// non-zero exit before the first marker, so MountTables has no answer and the
// check fails closed. stat's message, which names the path, is kept in a
// variable and never printed.
//
// Then it prints the VM's own mount table (the one of head, run from the ssh
// session, in the VM's mount namespace, where dockerd's binds are made) and the
// one of process @PID@, each after its marker line, then the end marker. A
// table it cannot read ends it with a non-zero exit. The kernel writes both:
// /proc/<pid>/mountinfo is readable whatever that process's user or dumpable
// state.
const mountTablesScript = `for e in @LIST@; do
p=$(printf %s "$e" | base64 -d; echo x)
r=$(LC_ALL=C stat -- "${p%x}" 2>&1 >/dev/null) || case $r in
*': No such file or directory'|*': Not a directory') ;;
*) exit 1;;
esac
done >/dev/null 2>&1
echo '` + mountTablesHostMark + `'
head -c @CAP@ /proc/self/mountinfo || exit 1
echo '` + mountTablesBoxMark + `'
head -c @CAP@ /proc/@PID@/mountinfo || exit 1
echo '` + mountTablesEndMark + `'
`

// MountTables returns, from ONE `colima ssh`, the box VM's own mount table and
// the one of process pid in the VM (a box's first process, as docker numbers it
// there): what the mount check of a reused box compares, read where dockerd
// runs and never inside the box (#442). Before it reads them it looks up each
// path of look in the VM (see mountTablesScript): the host paths of the mounts
// the check compares, so a bind virtiofs would detach on its next lookup is
// detached before the table shows it. A path that is not absolute or holds a
// NUL byte names nothing the VM could look up as listed, and is left out. Like
// PathIDs it only asks: a stopped VM is an error, never a start.
//
// It fails closed: an error for a pid not above 0 (before any exec), a failed
// exec (a lookup that failed for another reason than the path being gone ends
// the script so), an answer without the three marker lines once each and in
// order, and a table over mountTableCap. Lines outside the markers (colima or
// lima chatter) are dropped, and so is a carriage return at a line's end. The
// tables are returned as raw bytes; the box package parses them.
func (v *VM) MountTables(ctx context.Context, pid int, look []string) (host, box []byte, err error) {
	if pid <= 0 {
		return nil, nil, errors.New("reading mount tables in the box VM: no process id for the box")
	}
	if err := v.preflight(); err != nil {
		return nil, nil, err
	}
	var words []string
	for _, p := range look {
		if filepath.IsAbs(p) && strings.IndexByte(p, 0) < 0 {
			words = append(words, base64.StdEncoding.EncodeToString([]byte(p)))
		}
	}
	script := strings.NewReplacer("@PID@", strconv.Itoa(pid), "@CAP@", strconv.Itoa(mountTableCap+1),
		"@LIST@", strings.Join(words, " ")).Replace(mountTablesScript)
	out, err := v.r.Run(ctx, v.env(), v.Config().ColimaBin, "ssh", "--profile", Profile, "--", "sh", "-c", script)
	if err != nil {
		return nil, nil, fmt.Errorf("reading mount tables in the box VM: %w", err)
	}
	return splitMountTables(out)
}

// splitMountTables cuts MountTables' answer at its marker lines: the host table
// between the host and box markers, the box's between the box and end markers,
// each line given back with its newline.
func splitMountTables(out string) (host, box []byte, err error) {
	lines := strings.Split(out, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	at := map[string]int{}
	for i, l := range lines {
		switch l {
		case mountTablesHostMark, mountTablesBoxMark, mountTablesEndMark:
			if _, dup := at[l]; dup {
				return nil, nil, errors.New("reading mount tables in the box VM: a marker line came twice")
			}
			at[l] = i
		}
	}
	h, hok := at[mountTablesHostMark]
	b, bok := at[mountTablesBoxMark]
	e, eok := at[mountTablesEndMark]
	if !hok || !bok || !eok || !(h < b && b < e) {
		return nil, nil, errors.New("reading mount tables in the box VM: the answer has not the expected marker lines")
	}
	host, box = section(lines[h+1:b]), section(lines[b+1:e])
	if len(host) > mountTableCap || len(box) > mountTableCap {
		return nil, nil, fmt.Errorf("reading mount tables in the box VM: a mount table is over %d bytes", mountTableCap)
	}
	return host, box, nil
}

// section is lines, each followed by a newline; empty for none.
func section(lines []string) []byte {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}
