package boxvm

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// CgroupRef is a running box as the VM's docker sees it: its init pid in the
// VM and its full container id.
type CgroupRef struct {
	Pid int
	ID  string
}

var cgroupContainerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// boxCgroupsScript runs in the VM, under `sh -c`: Ubuntu's dash and GNU
// coreutils. @LIST@ is the space-separated `<pid>:<id>` words, nothing else:
// the pid is decimal digits and the id 64 lowercase hex (BoxCgroups refuses
// anything else before the script is built), so no word holds a byte a shell
// reads as syntax. P, G and K are fixed roots (/proc, the cgroup v2 mount, the
// docker root); they are variables only so a Linux test can point the same
// text at a fake tree.
//
// It prints, in order:
//   - `cgroupv1` when the VM has no cgroup v2 mount;
//   - per box: `box <id> gone` (no /proc/<pid>/cgroup), `box <id> unreadable`
//     (it is there but cannot be read), `box <id> nov2` (it has no "0::"
//     line), `box <id> mismatch` (the "0::" path is not absolute and clean,
//     or has no segment that is exactly <id> or docker-<id>.scope), or
//     `box <id> begin`, then `file <name>` and the file's contents for each
//     file cat could read (one it cannot is absent, as on Linux), then
//     `box <id> end`. The files
//     are read from the container's own cgroup: the path cut right after the
//     first such segment, never a deeper child the box's init moved into
//     (what health.containerScope does on Linux);
//   - `nproc <n>`, the MemTotal and MemAvailable lines of /proc/meminfo, and
//     `df <size> <avail>` (bytes) for the docker root when it exists;
//   - `done`, last, so a cut answer shows.
const boxCgroupsScript = `P=/proc
G=/sys/fs/cgroup
K=/var/lib/docker
if [ ! -r "$G/cgroup.controllers" ]; then echo "cgroupv1"; fi
for w in @LIST@; do
p=${w%%:*}; id=${w#*:}
l=$(grep -m 1 '^0::' "$P/$p/cgroup" 2>/dev/null); e=$?
if [ "$e" -eq 1 ]; then echo "box $id nov2"; continue; fi
if [ "$e" -ne 0 ]; then
if [ -e "$P/$p/cgroup" ]; then echo "box $id unreadable"; else echo "box $id gone"; fi
continue
fi
c=${l#0::}
case $c in /*) ;; *) echo "box $id mismatch"; continue;; esac
case $c/ in *//*|*/./*|*/../*) echo "box $id mismatch"; continue;; esac
s= r=${c#/}
while [ -n "$r" ]; do
g=${r%%/*}; s=$s/$g
if [ "$g" = "$id" ] || [ "$g" = "docker-$id.scope" ]; then break; fi
case $r in */*) r=${r#*/};; *) r= s=;; esac
done
[ -n "$s" ] || { echo "box $id mismatch"; continue; }
echo "box $id begin"
for f in memory.current memory.max memory.events memory.pressure memory.stat cpu.stat cpu.max; do
if v=$(cat "$G$s/$f" 2>/dev/null); then echo "file $f"; printf '%s\n' "$v"; fi
done
echo "box $id end"
done
echo "nproc $(nproc)"
grep -E '^(MemTotal|MemAvailable):' "$P/meminfo"
df -B1 --output=size,avail "$K" 2>/dev/null | tail -n 1 | sed 's/^/df /'
echo "done"
`

// BoxCgroups reads the cgroup files of the given boxes, and the VM's own
// cores, memory and docker-root disk, through ONE `colima ssh` running a
// fixed script (boxCgroupsScript); the raw answer is for the caller to parse.
// With no refs the script still runs, for the VM's numbers. A pid that is not
// positive or an id that is not 64 lowercase hex is refused before anything
// runs. Like PathIDs it only asks: it never starts the VM, and the caller
// checks the VM runs and bounds ctx.
func (v *VM) BoxCgroups(ctx context.Context, refs []CgroupRef) (string, error) {
	words := make([]string, len(refs))
	for i, r := range refs {
		if r.Pid <= 0 {
			return "", fmt.Errorf("reading box cgroups in the box VM: box %d has no running pid", i+1)
		}
		if !cgroupContainerID.MatchString(r.ID) {
			return "", fmt.Errorf("reading box cgroups in the box VM: box %d is not a full container id", i+1)
		}
		words[i] = strconv.Itoa(r.Pid) + ":" + r.ID
	}
	if err := v.preflight(); err != nil {
		return "", err
	}
	script := strings.Replace(boxCgroupsScript, "@LIST@", strings.Join(words, " "), 1)
	out, err := v.r.Run(ctx, v.env(), v.Config().ColimaBin, "ssh", "--profile", Profile, "--", "sh", "-c", script)
	if err != nil {
		return "", fmt.Errorf("reading box cgroups in the box VM: %w", err)
	}
	return out, nil
}
