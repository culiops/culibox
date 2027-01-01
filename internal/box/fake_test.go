package box

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/extraca"
)

// fakeClient records docker calls so every unit test runs without a daemon.
type fakeClient struct {
	mu         sync.Mutex
	runCount   int
	runArgs    [][]string
	stopCount  int
	stopped    []string
	existing   []string // names ListByLabel reports
	scratch    []string // names ListByLabel reports for the CA-scratch label
	running    map[string]bool
	exited     map[string]bool   // present but not running
	states     map[string]string // a listed state other than running/exited ("paused", "restarting"), by name
	inspectErr error
	stopFails  int               // the next N Stop calls fail and leave the container running
	stopHook   func(name string) // runs after Stop removed the box, with no lock held
	sysbox     bool
	// runtimeErr fails HasRuntime (a daemon that cannot be asked); runtimeCalls
	// counts the asks; runtimeHook runs first, with no lock held, so a test can
	// hold a probe open (it answers its own error to end the probe early).
	runtimeErr   error
	runtimeCalls int
	runtimeHook  func(ctx context.Context) error

	// inspectHook runs inside Inspect, before it answers and with no lock held,
	// so a test can land an event exactly in the window between the sweep's
	// snapshot and its re-check without racing real goroutines.
	inspectHook func(name string)

	// labels holds every --label k=v of each Run, keyed by --name, so ListBoxes
	// reports the workspace/instance/exclusive/claims labels docker would.
	labels map[string]map[string]string
	// others are boxes of another instance (or foreign rows carrying the
	// instance label). ListBoxes returns them only for the bare LabelInstance
	// filter, as docker would for `--filter label=<key>`.
	others  []BoxInfo
	listErr error
	// listCalls and inspectCalls count ListBoxes and Inspect.
	listCalls, inspectCalls int

	// mounts holds the bind destinations of each box, as `docker inspect`
	// reports them: recorded from every --mount of a Run, or set by a test to
	// stand for a box created by an older build. mountsErr fails InspectMounts
	// for a running box.
	mounts    map[string][]string
	mountsErr error
	bindErr   error // fails BindSource alone (InspectMounts still works)
	// sources is, per box, each bind's host path by in-box destination, recorded
	// from every --mount of a Run (a test overrides one to stand for a box made
	// by an older build). BindSource reads it.
	sources map[string]map[string]string
	// mountIDs is, per box and in-box destination, the identity of what each
	// bind's source was when Run ran: os.Stat follows symlinks, as docker does at
	// that moment, so a path flipped to a link afterwards does not change it. A
	// source that cannot be stat'ed records nothing. inBoxStat reads it.
	mountIDs map[string]map[string]FileID
	// idOf, when set, stands in for hostID as the fake's view of a host path's
	// identity (what Run records and what a dropped bind shows), so a test can
	// make a path show an inode number again with another birth time, as ext4
	// does after two saves by rename (#400). nil: hostID.
	idOf func(p string) (FileID, error)

	// runHook answers a Run before it is recorded or counted (handled=true),
	// so a test can serve the image/create/cp/rm calls of caBundle without
	// disturbing the run counters.
	runHook func(args []string) (out string, handled bool, err error)
	// stdoutHook answers a Stdout; an unhandled Stdout fails the test's
	// expectations loudly (empty output, error) rather than reaching Run.
	stdoutHook func(args []string) (out string, handled bool, err error)

	// execs records every `docker exec` asked of the fake (Run or Stdout), hooked
	// or not, so a test can pin that a reused box is never exec'd into (#442).
	execs [][]string

	// pids is each running box's first process, as InitProcess answers: a new one
	// per Run, or one made on the first ask for a box a test seeded. Every pid is
	// registered in fakePids, so procMountTables (fakeProcMountTables in the
	// tests) serves this fake's mount tables for it (mountTables). initErr fails
	// InitProcess.
	pids    map[string]int
	initErr error
	// roots is, per box and in-box destination, the path each bind's source
	// resolved to when Run ran (symlinks followed, as docker does): the root of
	// that bind in the box's mount table.
	roots map[string]map[string]string
	// shown, set by a test, overrides the box's mount table at a destination:
	// the root shown there, or "" for no entry at all (a bind detached, moved or
	// replaced in a way the model does not derive from the host).
	shown map[string]map[string]string
	// tablesErr fails the mount table read; tablesHook rewrites the tables it
	// serves (host, box) after the model built them. tableReads counts reads.
	tablesErr  error
	tablesHook func(host, box string) (string, string)
	tableReads int
	// looks is, per mount table read, the paths it was given to look up first.
	looks [][]string
	// lazyDetach models a filesystem whose kernel learns that a host path was
	// replaced only when something looks that path up again: virtiofs in the
	// box VM, or a network filesystem (FUSE and NFS revalidate a cached entry on
	// lookup, and drop the binds made on one that went stale). A bind nested in
	// the workspace whose host path was replaced then keeps its entry, root as
	// made, until a mount table read is given its source to look up first, which
	// detaches it for good (detached, per box and destination). The in-box stat
	// is such a lookup itself, so inBoxStat is the same either way.
	lazyDetach bool
	detached   map[string]map[string]bool
}

// fakePids maps every pid a fake client handed out to the fake and box it
// stands for. The pids start far above any real one (Linux caps them at 2^22),
// so a real pid (the dockerit tests' boxes) falls through to the real /proc.
var (
	fakePidsMu  sync.Mutex
	fakePids    = map[int]fakeBoxRef{}
	fakeNextPid = 1 << 30
)

type fakeBoxRef struct {
	f    *fakeClient
	name string
}

// fakeProcMountTables is procMountTables in this package's tests (TestMain): the
// fake client's model of the tables for a pid one handed out, after the
// lookups of look, the real /proc for any other.
func fakeProcMountTables(ctx context.Context, pid int, look []string) (host, box []byte, err error) {
	fakePidsMu.Lock()
	ref, ok := fakePids[pid]
	fakePidsMu.Unlock()
	if !ok {
		return readProcMountTables(ctx, pid, look)
	}
	return ref.f.mountTables(ref.name, pid, look)
}

// newPidLocked gives box name a new first process. Caller holds f.mu.
func (f *fakeClient) newPidLocked(name string) int {
	fakePidsMu.Lock()
	fakeNextPid++
	pid := fakeNextPid
	fakePids[pid] = fakeBoxRef{f, name}
	fakePidsMu.Unlock()
	f.pids[name] = pid
	return pid
}

// fakeContainerID is the full id the fake gives the box whose first process is
// pid: 64 lowercase hex digits, one per pid, so a box made again gets another.
func fakeContainerID(pid int) string {
	sum := sha256.Sum256([]byte(strconv.Itoa(pid)))
	return hex.EncodeToString(sum[:])
}

func (f *fakeClient) InitProcess(_ context.Context, name string) (int, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.initErr != nil {
		return 0, "", f.initErr
	}
	if !f.running[name] {
		return 0, "", errors.New("docker inspect " + name + ": not a running box's process and id")
	}
	pid, ok := f.pids[name]
	if !ok {
		pid = f.newPidLocked(name)
	}
	return pid, fakeContainerID(pid), nil
}

// fakeHostTable is the host's mount table in the fake's model: one filesystem
// at /, so a host path's root in it is the path itself.
const fakeHostTable = "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro\n" +
	"23 22 0:21 / /proc rw,nosuid,nodev,noexec,relatime shared:12 - proc proc rw\n"

// mountTables is what /proc answers, in the fake's model, for the host's mount
// table and the one of box name's first process pid (see boxTableLocked), once
// each path of look was looked up (see lazyDetach). A pid that is no longer the
// box's first process (it was made again, or stopped) reads as gone, as /proc
// says of a process that ended.
func (f *fakeClient) mountTables(name string, pid int, look []string) (host, box []byte, err error) {
	f.mu.Lock()
	f.tableReads++
	f.looks = append(f.looks, slices.Clone(look))
	f.lookUpLocked(name, look)
	if f.tablesErr != nil {
		f.mu.Unlock()
		return nil, nil, f.tablesErr
	}
	if f.pids[name] != pid || !f.running[name] {
		f.mu.Unlock()
		return nil, nil, fmt.Errorf("open /proc/%d/mountinfo: no such file or directory", pid)
	}
	h, b := fakeHostTable, f.boxTableLocked(name, pid)
	hook := f.tablesHook
	f.mu.Unlock()
	if hook != nil {
		h, b = hook(h, b)
	}
	return []byte(h), []byte(b), nil
}

// lookUpLocked is the lookup of each of paths, in the lazyDetach model: a bind
// of box name nested in its workspace whose source is one of them and was
// replaced since docker ran is detached. Caller holds f.mu.
func (f *fakeClient) lookUpLocked(name string, paths []string) {
	if !f.lazyDetach {
		return
	}
	for dst, src := range f.sources[name] {
		id, ok := f.mountIDs[name][dst]
		if !ok || !slices.Contains(paths, src) || !f.nestedLocked(name, dst) {
			continue
		}
		if now, err := f.hostIDLocked(src); err != nil || !now.Same(id) {
			if f.detached[name] == nil {
				f.detached[name] = map[string]bool{}
			}
			f.detached[name][dst] = true
		}
	}
}

// nestedLocked reports whether dst is strictly inside box name's workspace.
// Caller holds f.mu.
func (f *fakeClient) nestedLocked(name, dst string) bool {
	ws := f.labels[name][LabelWorkspace]
	return ws != "" && strings.HasPrefix(dst, strings.TrimSuffix(ws, "/")+"/")
}

// boxTableLocked is box name's mount table: its root, /proc, the /etc/hostname
// bind of its own container folder (which names it, see tableNamesBox), then one
// bind per destination docker reports (mounts) whose root is bindRootLocked's.
// Caller holds f.mu.
func (f *fakeClient) boxTableLocked(name string, pid int) string {
	var b strings.Builder
	b.WriteString("600 500 0:60 / / rw,relatime master:1 - overlay overlay rw\n")
	b.WriteString("601 600 0:61 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw\n")
	fmt.Fprintf(&b, "602 600 8:1 /var/lib/docker/containers/%s/hostname /etc/hostname rw,relatime - ext4 /dev/sda1 rw\n", fakeContainerID(pid))
	for i, dst := range f.mounts[name] {
		root, ok := f.bindRootLocked(name, dst)
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "%d 600 8:1 %s %s ro,relatime - ext4 /dev/sda1 rw\n", 610+i, escapeMountField(root), escapeMountField(dst))
	}
	return b.String()
}

// bindRootLocked is the root the box's mount table shows for its bind at dst,
// ok false when it has no entry there. It models the kernel as inBoxStat does
// (#400): a bind strictly inside the workspace bind is detached once its host
// path no longer has the identity Run recorded (replaced, moved aside or
// deleted), so it has no entry; with lazyDetach, only once that path was
// looked up since (detached), and until then its entry stands as made. Any other bind holds what Run mounted: its root
// is the path that resolved to, while that path still has the file, else the
// path with "//deleted", which is how the kernel shows a root no longer there.
// A destination Run recorded no identity for (a /srv/ path a test scripts, which
// is not on the host) keeps its root as made; one Run never made (a box a test
// seeded) shows its own path. A test's shown overrides all of it. Caller holds
// f.mu.
func (f *fakeClient) bindRootLocked(name, dst string) (string, bool) {
	if over, ok := f.shown[name][dst]; ok {
		return over, over != ""
	}
	root, made := f.roots[name][dst]
	if !made {
		return dst, true
	}
	id, ok := f.mountIDs[name][dst]
	if !ok {
		return root, true
	}
	if f.nestedLocked(name, dst) {
		now, err := f.hostIDLocked(f.sources[name][dst])
		held := err == nil && now.Same(id)
		if !held && f.lazyDetach && !f.detached[name][dst] {
			return root, true // replaced, but not looked up since: not noticed yet
		}
		return root, held
	}
	if now, err := f.hostIDLocked(root); err != nil || !now.Same(id) {
		return root + "//deleted", true
	}
	return root, true
}

// escapeMountField is a root or mount point as the kernel prints it in a mount
// table: space, tab, newline and backslash as \ooo.
func escapeMountField(s string) string {
	return strings.NewReplacer("\\", "\\134", " ", "\\040", "\t", "\\011", "\n", "\\012").Replace(s)
}

// showAt sets what box name's mount table shows at dst (see shown): a root, or
// "" for no entry.
func (f *fakeClient) showAt(name, dst, root string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shown[name] == nil {
		f.shown[name] = map[string]string{}
	}
	f.shown[name][dst] = root
}

// reads is how many times the box mount tables were read.
func (f *fakeClient) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tableReads
}

// execCount is how many `docker exec` calls reached the fake.
func (f *fakeClient) execCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.execs)
}

// recordExec notes args when it is a `docker exec`.
func (f *fakeClient) recordExec(args []string) {
	if len(args) == 0 || args[0] != "exec" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, append([]string(nil), args...))
}

func newFake() *fakeClient {
	return &fakeClient{running: map[string]bool{}, exited: map[string]bool{}, labels: map[string]map[string]string{},
		mounts: map[string][]string{}, sources: map[string]map[string]string{}, mountIDs: map[string]map[string]FileID{},
		pids: map[string]int{}, roots: map[string]map[string]string{}, shown: map[string]map[string]string{},
		detached: map[string]map[string]bool{}}
}

func (f *fakeClient) Stdout(_ context.Context, args []string) (string, error) {
	f.recordExec(args)
	f.mu.Lock()
	hook := f.stdoutHook
	f.mu.Unlock()
	if hook != nil {
		if out, handled, err := hook(args); handled {
			return out, err
		}
	}
	// The in-box identity check (checkMountIDs).
	if len(args) > 2 && args[0] == "exec" && args[2] == "/usr/bin/stat" {
		return f.inBoxStat(args)
	}
	// docker info: a host with 8 GiB, so spawning tests take the normal path and
	// do not log the unreadable-MemTotal fallback. A test overrides it via stdoutHook.
	if strings.Join(args, " ") == "info --format {{.MemTotal}}" {
		return "8589934592", nil
	}
	return "", errors.New("fake: unexpected Stdout " + strings.Join(args, " "))
}

// inBoxStat answers `exec <name> /usr/bin/stat -c %d:%i:%.9W -- p...` as the box
// would: each p shows what Run mounted there (mountIDs), else the identity the
// path has now (a box a test seeded, or one an older build made). Any failure is
// an error, as a failing docker exec is.
//
// It models the kernel (#400; Linux 3.18 "vfs: Lazily remove mounts on unlinked
// files and directories", measured on a real host): a bind whose destination is
// strictly inside the box's workspace bind is detached once its host path is
// replaced, renamed aside or deleted, and the box then sees the host's current
// path through the writable workspace. So such a destination whose source no
// longer has the identity Run recorded shows the source's identity now, and one
// whose source is gone fails as stat does on a missing path. A file and a folder
// behave alike. A destination outside the workspace keeps what Run recorded: its
// mountpoint is the box's own, which the host cannot unlink.
func (f *fakeClient) inBoxStat(args []string) (string, error) {
	if len(args) < 7 || args[0] != "exec" || args[2] != "/usr/bin/stat" || args[3] != "-c" || args[4] != inBoxStatFormat || args[5] != "--" {
		return "", errors.New("fake: unexpected in-box stat " + strings.Join(args, " "))
	}
	name := args[1]
	var lines []string
	for _, p := range args[6:] {
		f.mu.Lock()
		id, ok := f.mountIDs[name][p]
		src, ws := f.sources[name][p], f.labels[name][LabelWorkspace]
		nested := ok && ws != "" && strings.HasPrefix(p, strings.TrimSuffix(ws, "/")+"/")
		var err error
		switch {
		case nested:
			// Nested in the workspace: the bind holds only while its source is
			// the file Run mounted.
			id, err = f.hostIDLocked(src)
		case !ok:
			id, err = f.hostIDLocked(p)
		}
		f.mu.Unlock()
		if err != nil {
			return "", fmt.Errorf("docker exec: exit status 1: stat: cannot statx '%s': %v", p, err)
		}
		lines = append(lines, statLine(id))
	}
	return strings.Join(lines, "\n"), nil
}

// hostIDLocked is the fake's view of host path p: idOf when a test set one,
// else hostID. Caller holds f.mu.
func (f *fakeClient) hostIDLocked(p string) (FileID, error) {
	if f.idOf != nil {
		return f.idOf(p)
	}
	return hostID(p)
}

// statLine is id as GNU stat prints inBoxStatFormat: an unknown birth time
// (Birth 0) as 0.000000000, measured with coreutils 9.1 on /proc.
func statLine(id FileID) string {
	return fmt.Sprintf("%d:%d:%d.%09d", id.Dev, id.Ino, id.Birth/1e9, id.Birth%1e9)
}

func (f *fakeClient) Run(_ context.Context, args []string) (string, error) {
	f.recordExec(args)
	f.mu.Lock()
	hook := f.runHook
	f.mu.Unlock()
	if hook != nil {
		if out, handled, err := hook(args); handled {
			return out, err
		}
	}
	if args[0] == "exec" {
		return "", nil // no container is made
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runCount++
	f.runArgs = append(f.runArgs, args)
	var name string
	lbl := map[string]string{}
	var dsts []string
	srcs := map[string]string{}
	ids := map[string]FileID{}
	roots := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--name":
			name = args[i+1]
		case "--mount":
			var src, dst string
			for _, opt := range strings.Split(args[i+1], ",") {
				if d, ok := strings.CutPrefix(opt, "dst="); ok {
					dsts = append(dsts, d)
					dst = d
				}
				if s, ok := strings.CutPrefix(opt, "src="); ok {
					src = s
				}
			}
			if dst != "" {
				srcs[dst] = src
				if id, err := f.hostIDLocked(src); err == nil {
					ids[dst] = id
				}
				roots[dst] = filepath.Clean(src)
				if real, err := filepath.EvalSymlinks(src); err == nil {
					roots[dst] = real
				}
			}
		case "--label":
			if k, v, ok := strings.Cut(args[i+1], "="); ok {
				lbl[k] = v
			}
		}
	}
	for i, a := range args {
		if a == "--name" && i+1 < len(args) {
			if f.exited[args[i+1]] {
				// What real docker answers when an exited box still holds the name.
				return "", errors.New("docker run: Conflict. The container name \"" + args[i+1] + "\" is already in use")
			}
			f.running[args[i+1]] = true
			delete(f.exited, args[i+1])
		}
	}
	if name != "" {
		f.labels[name] = lbl
		f.mounts[name] = dsts
		f.sources[name] = srcs
		f.mountIDs[name] = ids
		f.roots[name] = roots
		delete(f.shown, name)
		delete(f.detached, name)
		f.newPidLocked(name)
	}
	return "container-id", nil
}

// seedRecord gives a box a test seeded the empty LabelFileIDs record every box
// this build makes carries, so reuse takes it for a current box: without it an
// idle box is an older CuliBox's, which reuseRecord recreates before any other
// reuse check runs.
func (f *fakeClient) seedRecord(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.labels[name] == nil {
		f.labels[name] = map[string]string{}
	}
	f.labels[name][LabelFileIDs] = "[]"
}

func (f *fakeClient) Inspect(_ context.Context, name string) (State, error) {
	f.mu.Lock()
	hook := f.inspectHook
	f.mu.Unlock()
	if hook != nil {
		hook(name)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspectCalls++
	switch {
	case f.inspectErr != nil:
		return StateMissing, f.inspectErr
	case f.running[name]:
		return StateRunning, nil
	case f.exited[name]:
		return StateStopped, nil
	}
	return StateMissing, nil
}

func (f *fakeClient) ListBoxes(_ context.Context, filter string) ([]BoxInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	info := func(n, st string) BoxInfo {
		b := BoxInfo{Name: n, State: st}
		if l := f.labels[n]; l != nil {
			b.Workspace, b.Instance = l[LabelWorkspace], l[LabelInstance]
			b.Exclusive, b.Claims = l[LabelExclusive] == "1", l[LabelClaims] == "1"
		}
		return b
	}
	var out []BoxInfo
	for _, n := range f.existing {
		st := "exited"
		if f.running[n] {
			st = "running"
		}
		if s := f.states[n]; s != "" {
			st = s
		}
		out = append(out, info(n, st))
	}
	for n := range f.running {
		if !contains(f.existing, n) {
			out = append(out, info(n, "running"))
		}
	}
	for n := range f.exited {
		if !contains(f.existing, n) && !f.running[n] {
			out = append(out, info(n, "exited"))
		}
	}
	if filter == LabelInstance {
		out = append(out, f.others...)
	}
	return out, nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func (f *fakeClient) ListByLabel(_ context.Context, label string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(label, LabelCAScratch) {
		return append([]string(nil), f.scratch...), nil
	}
	return append([]string(nil), f.existing...), nil
}

func (f *fakeClient) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCount++
	f.stopped = append(f.stopped, name)
	if f.stopFails > 0 {
		f.stopFails--
		return errors.New("docker rm -f: daemon unreachable")
	}
	delete(f.running, name)
	delete(f.exited, name)
	if hook := f.stopHook; hook != nil {
		f.mu.Unlock()
		hook(name)
		f.mu.Lock()
	}
	return nil
}

func (f *fakeClient) InspectMounts(ctx context.Context, name string) (State, []string, BoxLabels, error) {
	st, err := f.Inspect(ctx, name)
	if err != nil || st != StateRunning {
		return st, nil, BoxLabels{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mountsErr != nil {
		return StateMissing, nil, BoxLabels{}, f.mountsErr
	}
	bl := BoxLabels{CA: f.labels[name][extraca.Label], Identity: f.labels[name][LabelIdentity] == "1", Workspace: f.labels[name][LabelWorkspace]}
	if v := f.labels[name][LabelFileIDs]; v != "" {
		var derr error
		if bl.FileIDs, derr = decodeFileIDs(v); derr != nil {
			bl.FileIDs, bl.FileIDsBad = nil, true
		}
	}
	return st, append([]string(nil), f.mounts[name]...), bl, nil
}

func (f *fakeClient) BindSource(_ context.Context, name, dst string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bindErr != nil {
		return "", f.bindErr
	}
	return f.sources[name][dst], nil
}

func (f *fakeClient) BindSources(_ context.Context, name string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bindErr != nil {
		return nil, f.bindErr
	}
	out := map[string]string{}
	for d, s := range f.sources[name] {
		out[d] = s
	}
	return out, nil
}

func (f *fakeClient) HasRuntime(ctx context.Context, name string) (bool, error) {
	f.mu.Lock()
	f.runtimeCalls++
	hook, err, sysbox := f.runtimeHook, f.runtimeErr, f.sysbox
	f.mu.Unlock()
	if hook != nil {
		if herr := hook(ctx); herr != nil {
			return false, herr
		}
	}
	if err != nil {
		return false, err
	}
	return sysbox && name == runtimeSysbox, nil
}

// runtimeProbes is how many times HasRuntime was asked.
func (f *fakeClient) runtimeProbes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runtimeCalls
}

// setDaemon sets what the next HasRuntime answers: err != nil stands for a
// daemon that cannot be asked (stopped, slow), sysbox for its runtime list.
func (f *fakeClient) setDaemon(sysbox bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sysbox, f.runtimeErr = sysbox, err
}

// runningBoxes lists the boxes the fake still runs.
func (f *fakeClient) runningBoxes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n, on := range f.running {
		if on {
			out = append(out, n)
		}
	}
	return out
}

func (f *fakeClient) stops() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopCount
}

func (f *fakeClient) runs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runCount
}

func (f *fakeClient) stoppedAny(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.stopped {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func newTestManagerWithFakeTTL(t *testing.T, ttl time.Duration) (*Manager, *fakeClient) {
	t.Helper()
	f := newFake()
	m, err := New(Options{
		DockerBin: "/usr/bin/docker",
		Image:     "culiops/agent-box:base",
		Instance:  "TEST",
		IdleTTL:   ttl,
		StateRoot: t.TempDir(),
		Client:    f,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A box a test stops runs its keep pass in the background, which writes in
	// the state root once the box has a kept-folder record (any spawn with a
	// profile). Registered after the state root's TempDir, so it runs first.
	t.Cleanup(m.WaitKeptPasses)
	return m, f
}

func newTestManagerWithFake(t *testing.T) (*Manager, *fakeClient) {
	t.Helper()
	return newTestManagerWithFakeTTL(t, time.Hour)
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m, _ := newTestManagerWithFake(t)
	return m
}

func newTestManagerWithInstance(t *testing.T, instance string) *Manager {
	t.Helper()
	f := newFake()
	m, err := New(Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: instance, IdleTTL: time.Hour, StateRoot: t.TempDir(), Client: f})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func newTestManagerWithSysbox(t *testing.T) *Manager {
	t.Helper()
	f := newFake()
	f.sysbox = true
	m, err := New(Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: "TEST", IdleTTL: time.Hour, StateRoot: t.TempDir(), Client: f})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func containsPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func countFlag(args []string, flag string) int {
	n := 0
	for _, a := range args {
		if a == flag {
			n++
		}
	}
	return n
}

func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met within " + limit.String())
}

func mustBoxName(t *testing.T, m *Manager, cwd string) string {
	t.Helper()
	n, err := m.boxName(cwd, BoxKey{})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// hostID is p's identity following symlinks, as docker does: what a bind mount
// of p shows inside a box, birth time included on Linux (statID).
func hostID(p string) (FileID, error) {
	return statID(p, true)
}

// What the box shows at a mount's destination is what the source resolved to
// when docker ran, not what it resolves to later.
func TestFakeInBoxStatShowsWhatRunResolved(t *testing.T) {
	root := t.TempDir()
	a, b, l := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "l")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(a, l); err != nil {
		t.Fatal(err)
	}
	f := newFake()
	if _, err := f.Run(context.Background(), []string{"run", "-d", "--name", "x", "--mount", "type=bind,src=" + l + ",dst=/w"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(l); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, l); err != nil {
		t.Fatal(err)
	}
	wantA, err := hostID(a)
	if err != nil {
		t.Fatal(err)
	}
	wantB, err := hostID(b)
	if err != nil {
		t.Fatal(err)
	}
	if wantA.Same(wantB) {
		t.Fatal("test setup: a and b share an identity")
	}
	out, err := f.Stdout(context.Background(), []string{"exec", "x", "/usr/bin/stat", "-c", inBoxStatFormat, "--", "/w"})
	if err != nil {
		t.Fatal(err)
	}
	if want := statLine(wantA); strings.TrimSpace(out) != want {
		t.Fatalf("in-box stat of /w = %q, want %q (a, what run resolved), not b's %s", out, want, statLine(wantB))
	}
}

// The fake's mount table (#442) models the same: a bind's root is what its
// source resolved to when docker ran, a later flip of the link changes nothing,
// and the folder moved away from that path shows as deleted. The table parses,
// and names its box.
func TestFakeMountTableShowsWhatRunResolved(t *testing.T) {
	root := ctxTmp(t)
	a, b, l := filepath.Join(root, "a b"), filepath.Join(root, "b"), filepath.Join(root, "l")
	mkdirs(t, a, b)
	if err := os.Symlink(a, l); err != nil {
		t.Fatal(err)
	}
	f := newFake()
	if _, err := f.Run(context.Background(), []string{"run", "-d", "--name", "x", "--mount", "type=bind,src=" + l + ",dst=/w"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(l); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, l); err != nil {
		t.Fatal(err)
	}
	rootAt := func() (string, bool) {
		t.Helper()
		pid, id, err := f.InitProcess(context.Background(), "x")
		if err != nil {
			t.Fatal(err)
		}
		_, bt, err := fakeProcMountTables(context.Background(), pid, nil)
		if err != nil {
			t.Fatal(err)
		}
		tbl, err := parseMountTable(bt)
		if err != nil {
			t.Fatal(err)
		}
		if err := tableNamesBox(tbl, id); err != nil {
			t.Fatal(err)
		}
		e, ok := visibleAt(tbl, "/w")
		return e.root, ok
	}
	if got, ok := rootAt(); !ok || got != a {
		t.Fatalf("root at /w = %q (%v), want %q (a, what run resolved)", got, ok, a)
	}
	if err := os.Rename(a, a+".old"); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, a)
	if got, ok := rootAt(); !ok || got != a+"//deleted" {
		t.Fatalf("root at /w = %q (%v), want %q once the folder is no longer at its path", got, ok, a+"//deleted")
	}
}

// With lazyDetach (virtiofs in the box VM, a network filesystem) the fake's
// table keeps a nested bind whose host path was replaced, root as made, until a
// read looks that path up first; from then on it is gone, as the binds of an
// entry found stale are. A bind outside the workspace is never detached.
func TestFakeMountTableDetachesOnALookupWhenLazy(t *testing.T) {
	root := ctxTmp(t)
	ws, out := filepath.Join(root, "ws"), filepath.Join(root, "out")
	mkdirs(t, ws, out)
	guard := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, guard, "# rules\n")
	f := newFake()
	f.lazyDetach = true
	if _, err := f.Run(context.Background(), []string{"run", "-d", "--name", "x", "--label", LabelWorkspace + "=" + ws,
		"--mount", "type=bind,src=" + ws + ",dst=" + ws,
		"--mount", "type=bind,src=" + guard + ",dst=" + guard + ",readonly",
		"--mount", "type=bind,src=" + out + ",dst=" + out + ",readonly"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, guard+".tmp", "# edited\n")
	if err := os.Rename(guard+".tmp", guard); err != nil {
		t.Fatal(err)
	}
	shows := func(look []string, p string) (string, bool) {
		t.Helper()
		pid, _, err := f.InitProcess(context.Background(), "x")
		if err != nil {
			t.Fatal(err)
		}
		_, bt, err := fakeProcMountTables(context.Background(), pid, look)
		if err != nil {
			t.Fatal(err)
		}
		tbl, err := parseMountTable(bt)
		if err != nil {
			t.Fatal(err)
		}
		e, ok := visibleAt(tbl, p)
		return e.root, ok
	}
	if r, ok := shows([]string{ws, out}, guard); !ok || r != guard {
		t.Fatalf("not looked up: %q (%v), want the entry as made", r, ok)
	}
	if _, ok := shows([]string{guard}, guard); ok {
		t.Fatal("looked up: the replaced guard's entry is still there")
	}
	if _, ok := shows(nil, guard); ok {
		t.Fatal("a detached bind came back")
	}
	if r, ok := shows([]string{out}, out); !ok || r != out {
		t.Fatalf("a bind outside the workspace: %q (%v), want it as made", r, ok)
	}
	f.mu.Lock()
	looks := slices.Clone(f.looks)
	f.mu.Unlock()
	if len(looks) != 4 || !slices.Equal(looks[1], []string{guard}) {
		t.Fatalf("looks = %q, want each read's paths recorded", looks)
	}
}
