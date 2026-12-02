package health

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// dockerInspectTimeout bounds the one `docker inspect` of a sample (spec 4.1).
const dockerInspectTimeout = 5 * time.Second

// Fixed reasons for a box read (never an error's own text, which can carry
// paths).
const (
	unavailNotRunning     = "box not running"
	unavailCgroupV1       = "needs cgroup v2"
	unavailCgroupMismatch = "cgroup path does not match the container"
	unavailCgroupRead     = "box cgroup not readable"
)

// errInspect is every failure of inspectBoxes: docker's own error text (which
// can carry paths) never passes through.
var errInspect = errors.New("docker did not answer about the boxes")

var (
	boxNameRe     = regexp.MustCompile(`^ab-box-[0-9a-f]{1,64}$`)
	containerIDRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	pidRe         = regexp.MustCompile(`^[0-9]{1,10}$`)
)

// cgroupFileNames are the files read for a box (spec 7.1).
var cgroupFileNames = []string{"memory.current", "memory.max", "memory.events", "memory.pressure", "memory.stat", "cpu.stat", "cpu.max"}

// BoxRef is a running box as docker sees it: its name, its full container id
// and its init pid on the host (on macOS, in the VM). Pid 0 is a box that is
// not running.
type BoxRef struct {
	Name, ID string
	Pid      int
}

// inspectBoxes asks docker for the id and init pid of the named boxes in one
// call. Names must be box names (ab-box-<hex>): anything else is refused
// before docker runs. Every answer line must name an asked box with a full
// id and a pid, else the whole answer is refused. docker exits non-zero when
// any named box is gone, so one box removed since the caller listed it fails
// the whole call (errInspect) for that sample.
func inspectBoxes(ctx context.Context, d Docker, names []string) ([]BoxRef, error) {
	if len(names) == 0 {
		return nil, nil
	}
	asked := make(map[string]bool, len(names))
	for _, n := range names {
		if !boxNameRe.MatchString(n) {
			return nil, errors.New("not a box name")
		}
		asked[n] = true
	}
	args := append([]string{"inspect", "--type", "container", "--format", "{{.Name}} {{.Id}} {{.State.Pid}}"}, names...)
	ictx, cancel := context.WithTimeout(ctx, dockerInspectTimeout)
	defer cancel()
	out, err := d.Stdout(ictx, args)
	if err != nil {
		return nil, errInspect
	}
	var refs []BoxRef
	for _, line := range strings.Split(out, "\n") {
		col := strings.Fields(line)
		if len(col) == 0 {
			continue
		}
		if len(col) != 3 {
			return nil, errInspect
		}
		name := strings.TrimPrefix(col[0], "/")
		if !asked[name] || !containerIDRe.MatchString(col[1]) || !pidRe.MatchString(col[2]) {
			return nil, errInspect
		}
		pid, err := strconv.Atoi(col[2])
		if err != nil {
			return nil, errInspect
		}
		refs = append(refs, BoxRef{Name: name, ID: col[1], Pid: pid})
	}
	return refs, nil
}

// BoxRead is what a reader found for one box: its cgroup files, or why not.
type BoxRead struct {
	Files       cgroupFiles
	Unavailable string
}

// VMRead is the box VM's own numbers (macOS); nil on Linux. MemConfigured is
// the VM's configured memory (box_vm_memory_gib); DiskUnavailable is why the
// docker-root disk numbers are absent while the rest are there.
type VMRead struct {
	Cores                  int
	MemTotal, MemAvailable int64
	DiskTotal, DiskFree    int64
	MemConfigured          int64
	DiskUnavailable        string
	Unavailable            string
}

// BoxReader reads the cgroups of running boxes. The result is keyed by
// BoxRef.Name and has one entry per ref.
type BoxReader interface {
	ReadBoxes(ctx context.Context, refs []BoxRef) (map[string]BoxRead, *VMRead, error)
}

// LinuxCgroups reads box cgroups from this host's kernel files: the box's
// init pid's /proc/<pid>/cgroup, then the files under the cgroup v2 mount.
// Nothing is read from inside a box, so a box cannot forge its numbers. Proc
// and Root are "/proc" and "/sys/fs/cgroup" when empty.
type LinuxCgroups struct {
	Proc, Root string
}

func (l LinuxCgroups) paths() (proc, root string) {
	proc, root = l.Proc, l.Root
	if proc == "" {
		proc = "/proc"
	}
	if root == "" {
		root = "/sys/fs/cgroup"
	}
	return proc, root
}

// ReadBoxes implements BoxReader. A box's cgroup path (the "0::" line) must
// hold its full container id as a whole segment and stay under Root, else the
// box is unavailable: a pid that is no longer the box's must not lend its
// numbers. The files are read from the container's own cgroup (containerScope),
// whichever child cgroup the init pid sits in.
func (l LinuxCgroups) ReadBoxes(ctx context.Context, refs []BoxRef) (map[string]BoxRead, *VMRead, error) {
	proc, root := l.paths()
	out := make(map[string]BoxRead, len(refs))
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		why := unavailCgroupRead
		if errors.Is(err, fs.ErrNotExist) {
			why = unavailCgroupV1 // no unified mount there
		}
		for _, r := range refs {
			out[r.Name] = BoxRead{Unavailable: why}
		}
		return out, nil, nil
	}
	fsys, err := os.OpenRoot(root)
	if err != nil {
		for _, r := range refs {
			out[r.Name] = BoxRead{Unavailable: unavailCgroupRead}
		}
		return out, nil, nil
	}
	defer fsys.Close()
	for _, r := range refs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		out[r.Name] = readBox(proc, fsys, r)
	}
	return out, nil, nil
}

// readBox reads one box's cgroup files through fsys (the cgroup v2 mount).
func readBox(proc string, fsys *os.Root, r BoxRef) BoxRead {
	if r.Pid <= 0 {
		return BoxRead{Unavailable: unavailNotRunning}
	}
	raw, err := readSmall(os.Open(filepath.Join(proc, strconv.Itoa(r.Pid), "cgroup")))
	if errors.Is(err, fs.ErrNotExist) {
		return BoxRead{Unavailable: unavailNotRunning}
	}
	if err != nil {
		return BoxRead{Unavailable: unavailCgroupRead}
	}
	cg, found := "", false
	for _, line := range strings.Split(raw, "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			cg, found = p, true
			break
		}
	}
	if !found {
		return BoxRead{Unavailable: unavailCgroupV1}
	}
	scope, ok := containerScope(cg, r.ID)
	if !ok {
		return BoxRead{Unavailable: unavailCgroupMismatch}
	}
	files := cgroupFiles{}
	for _, name := range cgroupFileNames {
		if s, err := readSmall(fsys.Open(scope + "/" + name)); err == nil {
			files[name] = s
		}
	}
	return BoxRead{Files: files}
}

// containerScope cuts a "0::" cgroup path right after the first segment that
// is the container's own cgroup: "docker-<id>.scope" (systemd driver, also
// rootless docker) or "<id>" (cgroupfs driver). The id must be a whole
// segment, not part of a longer one. Whatever sits below is the box's own
// doing (a child cgroup its init moved into) and never decides which caps
// are read. The result is relative to the cgroup mount, without a leading /.
func containerScope(cg, id string) (string, bool) {
	if !containerIDRe.MatchString(id) || !strings.HasPrefix(cg, "/") || path.Clean(cg) != cg {
		return "", false
	}
	segs := strings.Split(strings.TrimPrefix(cg, "/"), "/")
	for i, s := range segs {
		if s == id || s == "docker-"+id+".scope" {
			return strings.Join(segs[:i+1], "/"), true
		}
	}
	return "", false
}

// cgroupFileLimit bounds one read: these files are a few hundred bytes.
const cgroupFileLimit = 64 << 10

// readSmall reads what open returned, at most cgroupFileLimit bytes.
func readSmall(f *os.File, err error) (string, error) {
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, cgroupFileLimit))
	return string(b), err
}
