package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// #442: a box this spawn did not create may have the agent's processes in it,
// which can alter what a process of the box's user prints. Its mount check reads
// the box's mount table from outside the box instead, and execs nothing in it.

// reusedFixture is a box the fake started as docker run would, with ws as its
// workspace and three binds of a path onto itself: the workspace, the guard
// ws/CLAUDE.md and the context folder ctx. ms is what the check of it is asked:
// the workspace and the context folder without born (compared with the host's
// path), the guard with born (its identity when the box was made).
type reusedFixture struct {
	m                     *Manager
	f                     *fakeClient
	name, ws, guard, ctxD string
	ms                    []Mount
}

func newReusedFixture(t *testing.T) *reusedFixture {
	t.Helper()
	m, f := newTestManagerWithFake(t)
	root := ctxTmp(t)
	ws, ctxD := filepath.Join(root, "ws"), filepath.Join(root, "ctx")
	mkdirs(t, ws, ctxD)
	guard := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, guard, "# rules\n")
	name := "ab-box-0123456789ab"
	if _, err := f.Run(context.Background(), []string{"run", "-d", "--name", name, "--label", LabelWorkspace + "=" + ws,
		"--mount", "type=bind,src=" + ws + ",dst=" + ws,
		"--mount", "type=bind,src=" + guard + ",dst=" + guard + ",readonly",
		"--mount", "type=bind,src=" + ctxD + ",dst=" + ctxD + ",readonly"}); err != nil {
		t.Fatal(err)
	}
	ms := []Mount{
		{Host: ws, Box: ws, ID: hostIDPtr(t, ws), CheckID: true, kind: mountWorkspace},
		{Host: guard, Box: guard, ID: hostIDPtr(t, guard), CheckID: true, kind: mountGuard, born: hostIDPtr(t, guard)},
		{Host: ctxD, Box: ctxD, ID: hostIDPtr(t, ctxD), CheckID: true},
	}
	return &reusedFixture{m: m, f: f, name: name, ws: ws, guard: guard, ctxD: ctxD, ms: ms}
}

// check runs the reused box's check of x.ms.
func (x *reusedFixture) check() error {
	return x.m.checkMountIDs(context.Background(), x.name, x.ms, false, true)
}

// boxLineDev rewrites the device of the box table's entry at mount point p.
func boxLineDev(p, dev string) func(host, box string) (string, string) {
	return func(host, box string) (string, string) {
		lines := strings.Split(box, "\n")
		for i, l := range lines {
			if f := strings.Split(l, " "); len(f) > 4 && f[4] == escapeMountField(p) {
				f[2] = dev
				lines[i] = strings.Join(f, " ")
			}
		}
		return host, strings.Join(lines, "\n")
	}
}

// What the table shows decides the reused box's check, mount by mount, with the
// refusals the in-box stat gave: a guard with born passes while its entry is
// there and is dropped once it is gone; a mount without born must be the bind of
// the host's path now.
func TestReusedBoxIsComparedFromItsMountTable(t *testing.T) {
	const replacedWS = "the mounted folder is not the one that was checked (it was replaced since the box started); refusing"
	const replacedCtx = "the mounted path is not the checked one (it was replaced since the box started); refusing"
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, x *reusedFixture)
		want  func(x *reusedFixture) string // "" = passes
		class error
	}{
		{"every bind as docker made it", func(*testing.T, *reusedFixture) {}, nil, nil},
		{"guard entry gone (the bind detached)", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.guard, "") },
			func(x *reusedFixture) string { return "guard " + x.guard + ": " + droppedWhy + "; refusing" }, ErrWorkspaceMountChanged},
		{"guard saved by rename on the host (the kernel detaches its bind)", func(t *testing.T, x *reusedFixture) {
			writeFile(t, x.guard+".tmp", "# edited\n")
			if err := os.Rename(x.guard+".tmp", x.guard); err != nil {
				t.Fatal(err)
			}
		}, func(x *reusedFixture) string { return "guard " + x.guard + ": " + droppedWhy + "; refusing" }, ErrWorkspaceMountChanged},
		{"guard whose host path shows another file while its bind holds (compared with born alone)", func(_ *testing.T, x *reusedFixture) {
			x.ms[1].ID = &FileID{Dev: 1, Ino: 2}
		}, nil, nil},
		{"context with born replaced on the host since", func(t *testing.T, x *reusedFixture) {
			x.ms[2].born = hostIDPtr(t, x.ctxD)
			x.ms[2].ID = &FileID{Dev: 1, Ino: 2}
		}, func(x *reusedFixture) string { return "context_paths " + x.ctxD + ": " + replacedCtx }, ErrContextMountChanged},
		{"context with born whose entry is gone", func(t *testing.T, x *reusedFixture) {
			x.ms[2].born = hostIDPtr(t, x.ctxD)
			x.f.showAt(x.name, x.ctxD, "")
		}, func(x *reusedFixture) string { return "context_paths " + x.ctxD + ": " + droppedWhy + "; refusing" }, ErrContextMountChanged},
		{"workspace moved aside and made again", func(t *testing.T, x *reusedFixture) { replaceDir(t, x.ws) },
			func(x *reusedFixture) string { return "workspace " + x.ws + ": " + replacedWS }, ErrWorkspaceMountChanged},
		{"workspace entry is the folder's new path", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.ws, x.ws+".old") },
			func(x *reusedFixture) string { return "workspace " + x.ws + ": " + replacedWS }, ErrWorkspaceMountChanged},
		{"workspace entry deleted", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.ws, x.ws+"//deleted") },
			func(x *reusedFixture) string { return "workspace " + x.ws + ": " + replacedWS }, ErrWorkspaceMountChanged},
		{"workspace entry gone", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.ws, "") },
			func(x *reusedFixture) string { return "workspace " + x.ws + ": " + replacedWS }, ErrWorkspaceMountChanged},
		{"workspace entry on another filesystem", func(_ *testing.T, x *reusedFixture) { x.f.tablesHook = boxLineDev(x.ws, "8:9") },
			func(x *reusedFixture) string { return "workspace " + x.ws + ": " + replacedWS }, ErrWorkspaceMountChanged},
		{"context entry is another folder", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.ctxD, x.ctxD+"2") },
			func(x *reusedFixture) string { return "context_paths " + x.ctxD + ": " + replacedCtx }, ErrContextMountChanged},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newReusedFixture(t)
			c.setup(t, x)
			err := x.check()
			if c.want == nil {
				if err != nil {
					t.Fatalf("check = %v, want it to pass", err)
				}
			} else if want := c.want(x); err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, c.class) {
				t.Fatalf("check = %v, want %q (%v)", err, want, c.class)
			}
			if x.f.execCount() != 0 || x.f.reads() != 1 {
				t.Fatalf("execs=%d table reads=%d, want no exec into the box and one table read", x.f.execCount(), x.f.reads())
			}
		})
	}
}

// initAnswer is a fake client whose InitProcess answers what a test sets.
type initAnswer struct {
	*fakeClient
	pid int
	id  string
}

func (c initAnswer) InitProcess(context.Context, string) (int, string, error) {
	return c.pid, c.id, nil
}

// Any failure to read, parse or confirm the tables is a check that could not
// run, never a pass: the refusal names the first checked mount (the workspace)
// and says why, as a failed in-box stat did.
func TestReusedBoxCheckFailsClosed(t *testing.T) {
	line := "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"
	// A pid the fake never handed out is passed to readProcMountTables, this
	// host's /proc. On Linux the box's table is not there; elsewhere
	// the lookup of the first host path fails before any read, as the box VM
	// (Options.MountTables) is what reads the tables off Linux. Both refuse.
	noProcessWhy := "reading the box's mount table: open /proc/"
	if runtime.GOOS != "linux" {
		noProcessWhy = "reading the box's mount table: looking up a host path for the mount check needs Linux"
	}
	for _, c := range []struct {
		name  string
		setup func(x *reusedFixture)
		why   string
	}{
		{"docker cannot name the box's process", func(x *reusedFixture) { x.f.initErr = errors.New("docker inspect: daemon down") },
			"reading the box's first process: docker inspect: daemon down"},
		{"no pid", func(x *reusedFixture) { x.m.opts.Client = initAnswer{x.f, 0, testBoxID} },
			"docker gave no process or full id for the box"},
		{"a short id", func(x *reusedFixture) { x.m.opts.Client = initAnswer{x.f, x.f.pids[x.name], testBoxID[:12]} },
			"docker gave no process or full id for the box"},
		{"a pid no process has", func(x *reusedFixture) { x.m.opts.Client = initAnswer{x.f, 1 << 29, testBoxID} },
			noProcessWhy},
		{"the tables cannot be read", func(x *reusedFixture) { x.f.tablesErr = errors.New("permission denied") },
			"reading the box's mount table: permission denied"},
		{"the host table does not parse", func(x *reusedFixture) {
			x.f.tablesHook = func(h, b string) (string, string) { return h + "garbage\n", b }
		}, "reading the host's mount table: line 3 of the mount table is not a mount entry"},
		{"the box table does not parse", func(x *reusedFixture) {
			x.f.tablesHook = func(h, b string) (string, string) { return h, "1 2 3\n" + b }
		}, "reading the box's mount table: line 1 of the mount table is not a mount entry"},
		{"the box table is cut short", func(x *reusedFixture) {
			x.f.tablesHook = func(h, b string) (string, string) { return h, strings.TrimSuffix(b, "\n") }
		}, "reading the box's mount table: the mount table is cut short"},
		{"the box table is over the cap", func(x *reusedFixture) {
			x.f.tablesHook = func(h, b string) (string, string) { return h, b + strings.Repeat(line, maxMountTable/len(line)) }
		}, "reading the box's mount table: the mount table is over"},
		{"the box table is another box's", func(x *reusedFixture) {
			x.f.tablesHook = func(h, b string) (string, string) {
				return h, strings.ReplaceAll(b, fakeContainerID(x.f.pids[x.name]), strings.Repeat("f", 64))
			}
		}, "the mount table read is not the box's own"},
		{"the box table has no /etc/hostname", func(x *reusedFixture) {
			x.f.tablesHook = func(h, b string) (string, string) {
				var keep []string
				for _, l := range strings.SplitAfter(b, "\n") {
					if !strings.Contains(l, " /etc/hostname ") {
						keep = append(keep, l)
					}
				}
				return h, strings.Join(keep, "")
			}
		}, "the mount table read is not the box's own"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newReusedFixture(t)
			c.setup(x)
			err := x.check()
			want := "workspace " + x.ws + ": the in-box check could not run (" + c.why
			if !errors.Is(err, ErrWorkspaceMountChanged) || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("check = %v, want %q", err, want)
			}
			if x.f.execCount() != 0 {
				t.Fatalf("execs=%d, want no exec into the box", x.f.execCount())
			}
		})
	}
}

// End to end: a reused box's check that could not run keeps a box that has
// sessions and refuses the spawn, and removes an idle one and starts a fresh
// box, which is checked in it like any created box (refuseMountChanged as for
// a failed in-box stat). Nothing is exec'd into the reused box either way.
func TestReusedBoxCheckThatCannotRunKeepsALiveBoxAndRecreatesAnIdleOne(t *testing.T) {
	for _, idle := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "idle"}[idle], func(t *testing.T) {
			m, f := newTestManagerWithFake(t)
			sf := &statFake{out: "10:20:0"}
			sf.install(f)
			dir := t.TempDir()
			ms := ctxMounts(FileID{Dev: 10, Ino: 20})
			_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
			if err != nil {
				t.Fatal(err)
			}
			if idle {
				m.ReleaseBox(name)
			}
			f.mu.Lock()
			f.tablesErr = errors.New("the VM is stopped")
			execs := len(f.execs)
			f.mu.Unlock()
			_, _, _, err = m.Wrap(context.Background(), dir, "s2", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
			if idle {
				if err != nil {
					t.Fatalf("the spawn after the idle box was removed: %v", err)
				}
				if f.runs() != 2 || f.stops() != 1 || sf.n() != 2 {
					t.Fatalf("runs=%d stops=%d stats=%d, want the idle box removed and a fresh one checked in it", f.runs(), f.stops(), sf.n())
				}
				// The fresh box's stat is the only exec since.
				if f.execCount()-execs != 1 {
					t.Fatalf("execs since = %d, want the fresh box's stat alone", f.execCount()-execs)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "the in-box check could not run (reading the box's mount table: the VM is stopped)") {
				t.Fatalf("err = %v, want the check that could not run", err)
			}
			if !strings.Contains(err.Error(), "still runs 1 session(s) and is kept") || f.runs() != 1 || f.stops() != 0 {
				t.Fatalf("err = %v runs=%d stops=%d, want the live box kept", err, f.runs(), f.stops())
			}
			if f.execCount() != execs {
				t.Fatalf("execs since = %d, want none into the reused box", f.execCount()-execs)
			}
		})
	}
}

// A box this spawn created is still checked by the stat in it (the agent has
// not started), with no mount table read; reusing it reads the table and execs
// nothing. The pid the tables are read for is the one docker names.
func TestCreatedBoxIsStatedAndReusedBoxIsReadFromItsTable(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	sf := &statFake{out: "10:20:0\n11:21:0"}
	sf.install(f)
	var pids []int
	old := procMountTables
	procMountTables = func(ctx context.Context, pid int, look []string) ([]byte, []byte, error) {
		pids = append(pids, pid)
		return old(ctx, pid, look)
	}
	t.Cleanup(func() { procMountTables = old })
	dir := ctxTmp(t)
	ms := ctxMounts(FileID{Dev: 10, Ino: 20}, FileID{Dev: 11, Ino: 21})
	_, _, name, err := m.Wrap(context.Background(), dir, "s1", BoxKey{Context: "c"}, []string{"claude"}, nil, ms)
	if err != nil {
		t.Fatal(err)
	}
	want := inBoxStatArgv(name, append(wsStat(dir), "/srv/ctx0", "/srv/ctx1")...)
	if sf.n() != 1 || !slices.Equal(sf.calls[0], want) || f.reads() != 0 || len(pids) != 0 {
		t.Fatalf("created box: stats %v, table reads %d; want one stat %v and no table read", sf.calls, f.reads(), want)
	}
	execs := f.execCount()
	if _, _, _, err := m.Wrap(context.Background(), dir, "s2", BoxKey{Context: "c"}, []string{"claude"}, nil, ms); err != nil {
		t.Fatal(err)
	}
	if sf.n() != 1 || f.execCount() != execs || f.reads() != 1 {
		t.Fatalf("reused box: stats %d, execs since %d, table reads %d; want no stat, no exec and one table read",
			sf.n(), f.execCount()-execs, f.reads())
	}
	f.mu.Lock()
	pid := f.pids[name]
	f.mu.Unlock()
	if !slices.Equal(pids, []int{pid}) {
		t.Fatalf("tables read for pids %v, want the box's first process %d", pids, pid)
	}
}

// With a box VM (macOS) the tables are read by the Options.MountTables hook, in
// the VM, for the pid docker names there, and never from this host's /proc.
func TestReusedBoxInTheVMIsReadThroughTheHook(t *testing.T) {
	v := &vmFake{}
	m, f := vmManager(t, v, &statFake{})
	old := procMountTables
	procMountTables = func(context.Context, int, []string) ([]byte, []byte, error) {
		t.Error("this host's /proc was read for a box in the VM")
		return nil, nil, errors.New("not here")
	}
	t.Cleanup(func() { procMountTables = old })
	dir := ctxTmp(t)
	name, err := wrapWith(m, dir, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrapWith(m, dir, "s2", nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	pid := f.pids[name]
	f.mu.Unlock()
	v.mu.Lock()
	got := slices.Clone(v.pids)
	v.mu.Unlock()
	if !slices.Equal(got, []int{pid}) {
		t.Fatalf("hook asked for pids %v, want the reused box's %d once", got, pid)
	}
	// The hook is given the checked mounts' host paths to look up in the VM
	// before it reads the tables: here the workspace, the one mount checked.
	f.mu.Lock()
	looks := slices.Clone(f.looks)
	f.mu.Unlock()
	if len(looks) != 1 || !slices.Equal(looks[0], []string{dir}) {
		t.Fatalf("paths given to look up = %q, want the workspace %s", looks, dir)
	}
}

// The tables are read where no hook reads them from /proc: the box's first
// process and this process's own. On Linux both parse; elsewhere there is no
// /proc and the read fails, so the check fails closed (macOS sets the hook).
func TestProcMountTablesReadsProc(t *testing.T) {
	// A path that is not there is looked up too, and one that names nothing the
	// kernel could look up (a NUL byte, not absolute) is left out: neither stops
	// the read.
	look := []string{t.TempDir(), filepath.Join(t.TempDir(), "missing"), "/a\x00b", "relative"}
	host, box, err := readProcMountTables(context.Background(), os.Getpid(), look)
	if runtime.GOOS != "linux" {
		if err == nil {
			t.Fatal("read /proc where there is none")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"host": host, "box": box} {
		tbl, err := parseMountTable(b)
		if err != nil {
			t.Fatalf("%s table: %v", name, err)
		}
		if mountOf(tbl, "/") == nil {
			t.Fatalf("%s table has no mount at /", name)
		}
	}
	if _, _, err := readProcMountTables(context.Background(), 0, look); err == nil {
		t.Fatal("pid 0 was read")
	}
}

// #442: on this host every path is looked up before either table is read. A
// network filesystem's kernel learns that a path was replaced on the server
// only on a lookup, and drops the binds made on the stale entry then; read
// first, the table would still show them. A lookup that fails (lookUpHostPath
// says only a path that is not there is no failure) is a check that could not
// run: no further path is looked up and no table is read.
func TestProcMountTablesLooksThePathsUpFirst(t *testing.T) {
	var log []string
	oldLook, oldRead := lookUpHostPath, readMountTable
	t.Cleanup(func() { lookUpHostPath, readMountTable = oldLook, oldRead })
	lookUpHostPath = func(p string) error {
		log = append(log, "lookup "+p)
		if p == "/unsearchable/w" {
			return errors.New("permission denied")
		}
		return nil
	}
	readMountTable = func(p string) ([]byte, error) {
		log = append(log, "read "+p)
		return []byte(p + "\n"), nil
	}
	host, box, err := readProcMountTables(context.Background(), 42, []string{"/w s", "/w s/CLAUDE.md", "/gone"})
	if err != nil || string(host) != "/proc/self/mountinfo\n" || string(box) != "/proc/42/mountinfo\n" {
		t.Fatalf("tables %q %q, %v", host, box, err)
	}
	want := []string{"lookup /w s", "lookup /w s/CLAUDE.md", "lookup /gone", "read /proc/42/mountinfo", "read /proc/self/mountinfo"}
	if !slices.Equal(log, want) {
		t.Fatalf("calls = %q, want %q", log, want)
	}
	log = nil
	if _, _, err := readProcMountTables(context.Background(), 0, []string{"/w"}); err == nil || len(log) != 0 {
		t.Fatalf("pid 0: err=%v calls=%q, want a refusal before any lookup or read", err, log)
	}
	log = nil
	host, box, err = readProcMountTables(context.Background(), 42, []string{"/w", "/unsearchable/w", "/after"})
	if err == nil || !strings.Contains(err.Error(), "permission denied") || host != nil || box != nil {
		t.Fatalf("a failed lookup: tables %q %q, err %v; want the lookup's error and no table", host, box, err)
	}
	if want := []string{"lookup /w", "lookup /unsearchable/w"}; !slices.Equal(log, want) {
		t.Fatalf("calls = %q, want %q: nothing after the failed lookup", log, want)
	}
}

// viaVMHook makes x's manager read the tables through Options.MountTables, as
// on macOS (the fake's model, the same tables), and fails the test if this
// host's /proc is read instead.
func (x *reusedFixture) viaVMHook(t *testing.T) {
	t.Helper()
	x.m.opts.MountTables = fakeProcMountTables
	old := procMountTables
	procMountTables = func(context.Context, int, []string) ([]byte, []byte, error) {
		t.Error("this host's /proc was read for a box in the VM")
		return nil, nil, errors.New("not here")
	}
	t.Cleanup(func() { procMountTables = old })
}

// tableModes names the two ways the tables are read: on this host (Linux, no
// hook) and through the VM hook (macOS).
var tableModes = []struct {
	name string
	vm   bool
}{{"host", false}, {"vm", true}}

// #442: on a filesystem whose kernel learns that a host path was replaced only
// when the path is looked up again (virtiofs in the box VM, a network
// filesystem on Linux), the box's table still shows the bind of a guard replaced
// on the host until something looks the guard's path up; the agent's next touch
// would, and the guard would be writable. The check gives the table read the
// host path of every checked mount to look up first, so the guard is refused as
// dropped, not passed on an entry about to go.
func TestReusedBoxLooksItsMountsUpBeforeItsTableIsRead(t *testing.T) {
	for _, mode := range tableModes {
		t.Run(mode.name, func(t *testing.T) {
			x := newReusedFixture(t)
			if mode.vm {
				x.viaVMHook(t)
			}
			x.f.lazyDetach = true
			if err := x.check(); err != nil {
				t.Fatalf("nothing replaced: %v", err)
			}
			writeFile(t, x.guard+".tmp", "# edited\n")
			if err := os.Rename(x.guard+".tmp", x.guard); err != nil {
				t.Fatal(err)
			}
			err := x.check()
			if want := "guard " + x.guard + ": " + droppedWhy + "; refusing"; err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, ErrWorkspaceMountChanged) {
				t.Fatalf("check = %v, want %q", err, want)
			}
			x.f.mu.Lock()
			looks := slices.Clone(x.f.looks)
			x.f.mu.Unlock()
			want := []string{x.ws, x.guard, x.ctxD}
			if len(looks) != 2 || !slices.Equal(looks[0], want) || !slices.Equal(looks[1], want) {
				t.Fatalf("paths given to look up = %q, want each checked mount's host path %q on every read", looks, want)
			}
			if x.f.execCount() != 0 {
				t.Fatalf("execs=%d, want no exec into the box", x.f.execCount())
			}
		})
	}
}

// #442: a guard bound onto its own path (an in-place guard) is not passed on
// its entry's presence alone: the entry must also be the bind of what the host
// has at that path (its root that path inside the host mount holding it, and on
// that mount's filesystem, both from the mount tables: hostShows), or the guard
// is dropped. A mount with born that is not such a guard (a context path; a
// guard bound from another path) is still passed on presence and then compared
// as before, so its refusal stays the one it had.
func TestReusedBoxComparesAnInPlaceGuardsEntryWithTheHostPath(t *testing.T) {
	dropped := func(x *reusedFixture) string { return "guard " + x.guard + ": " + droppedWhy + "; refusing" }
	for _, mode := range tableModes {
		for _, c := range []struct {
			name  string
			setup func(t *testing.T, x *reusedFixture)
			want  func(x *reusedFixture) string // "" = passes
		}{
			{"the entry as docker made it", func(*testing.T, *reusedFixture) {}, nil},
			{"the entry's file deleted", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.guard, x.guard+"//deleted") }, dropped},
			{"the entry is another path", func(_ *testing.T, x *reusedFixture) { x.f.showAt(x.name, x.guard, x.guard+".old") }, dropped},
			{"the entry on another filesystem", func(_ *testing.T, x *reusedFixture) { x.f.tablesHook = boxLineDev(x.guard, "8:9") }, dropped},
			{"a guard bound from another path: presence alone", func(_ *testing.T, x *reusedFixture) {
				x.ms[1].Host = filepath.Join(x.ws, "AGENTS.md")
				x.f.showAt(x.name, x.guard, x.guard+"//deleted")
			}, nil},
			{"a context path with born: presence, then its identity", func(t *testing.T, x *reusedFixture) {
				x.ms[2].born = hostIDPtr(t, x.ctxD)
				x.f.showAt(x.name, x.ctxD, x.ctxD+".old")
			}, nil},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				x := newReusedFixture(t)
				if mode.vm {
					x.viaVMHook(t)
				}
				c.setup(t, x)
				err := x.check()
				if c.want == nil {
					if err != nil {
						t.Fatalf("check = %v, want it to pass", err)
					}
					return
				}
				if want := c.want(x); err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, ErrWorkspaceMountChanged) {
					t.Fatalf("check = %v, want %q", err, want)
				}
			})
		}
	}
}
