package health

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testID is a full 64-hex container id made of one repeated digit.
func testID(c byte) string { return strings.Repeat(string(c), 64) }

// cgroupTree is a temp /proc and /sys/fs/cgroup for LinuxCgroups.
type cgroupTree struct {
	t          *testing.T
	proc, root string
}

func newCgroupTree(t *testing.T, v2 bool) *cgroupTree {
	ct := &cgroupTree{t: t, proc: t.TempDir(), root: t.TempDir()}
	if v2 {
		ct.write(filepath.Join(ct.root, "cgroup.controllers"), "cpuset cpu io memory pids\n")
	}
	return ct
}

func (ct *cgroupTree) write(p, s string) {
	ct.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		ct.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		ct.t.Fatal(err)
	}
}

// box writes /proc/<pid>/cgroup pointing at cg and, under root, the files.
func (ct *cgroupTree) box(pid int, cg string, files cgroupFiles) {
	ct.write(filepath.Join(ct.proc, strconv.Itoa(pid), "cgroup"), "0::"+cg+"\n")
	for name, body := range files {
		ct.write(filepath.Join(ct.root, cg, name), body)
	}
}

func (ct *cgroupTree) reader() LinuxCgroups { return LinuxCgroups{Proc: ct.proc, Root: ct.root} }

func TestLinuxCgroupsReader(t *testing.T) {
	ct := newCgroupTree(t, true)
	idA, idB, idC := testID('a'), testID('b'), testID('c')
	ct.box(100, "/system.slice/docker-"+idA+".scope", without(cappedFiles(), "memory.pressure"))
	ct.box(200, "/system.slice/docker-"+idC+".scope", cappedFiles()) // box B's pid points at another container
	ct.box(400, "/docker/"+idA+"/../../escape", cappedFiles())
	ct.write(filepath.Join(ct.proc, "500", "cgroup"), "1:name=systemd:/docker/"+idA+"\n")
	refs := []BoxRef{
		{Name: "ab-box-a", ID: idA, Pid: 100},
		{Name: "ab-box-b", ID: idB, Pid: 200},
		{Name: "ab-box-0", ID: idB, Pid: 0},
		{Name: "ab-box-3", ID: idB, Pid: 300}, // no such process
		{Name: "ab-box-4", ID: idA, Pid: 400},
		{Name: "ab-box-5", ID: idA, Pid: 500},
		{Name: "ab-box-6", ID: "short", Pid: 100},
	}
	got, vm, err := ct.reader().ReadBoxes(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if vm != nil {
		t.Errorf("Linux has no box VM: %+v", vm)
	}
	if len(got) != len(refs) {
		t.Fatalf("one read per box, keyed by name: %v", got)
	}

	a, ok := got["ab-box-a"]
	if !ok || a.Unavailable != "" {
		t.Fatalf("box a: %+v", a)
	}
	want := without(cappedFiles(), "memory.pressure")
	if !reflect.DeepEqual(a.Files, want) {
		t.Errorf("box a files:\n got %v\nwant %v", a.Files, want)
	}
	st, why := statOf(refs[0], a)
	if why != "" {
		t.Fatal(why)
	}
	if b := boxFrom("ab-box-a", st, nil, time.Second, 4); b.PSIUnavailable != "kernel without PSI" {
		t.Errorf("no memory.pressure: PSIUnavailable %q", b.PSIUnavailable)
	}

	for name, reason := range map[string]string{
		"ab-box-b": "cgroup path does not match the container",
		"ab-box-0": "box not running",
		"ab-box-3": "box not running",
		"ab-box-4": "cgroup path does not match the container",
		"ab-box-5": "needs cgroup v2",
		"ab-box-6": "cgroup path does not match the container",
	} {
		if r := got[name]; r.Unavailable != reason || r.Files != nil {
			t.Errorf("%s: %q files %v, want %q and no files", name, r.Unavailable, r.Files, reason)
		}
	}
}

func TestLinuxCgroupsNeedsV2(t *testing.T) {
	ct := newCgroupTree(t, false)
	id := testID('a')
	ct.box(100, "/system.slice/docker-"+id+".scope", cappedFiles())
	got, _, err := ct.reader().ReadBoxes(context.Background(), []BoxRef{
		{Name: "ab-box-a", ID: id, Pid: 100}, {Name: "ab-box-b", ID: id, Pid: 0}})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ab-box-a", "ab-box-b"} {
		if got[n].Unavailable != "needs cgroup v2" || got[n].Files != nil {
			t.Errorf("%s: %+v, want needs cgroup v2", n, got[n])
		}
	}
}

func TestLinuxCgroupsDefaults(t *testing.T) {
	var l LinuxCgroups
	if p, r := l.paths(); p != "/proc" || r != "/sys/fs/cgroup" {
		t.Errorf("defaults %q %q", p, r)
	}
}

func TestLinuxCgroupsStopsOnCancel(t *testing.T) {
	ct := newCgroupTree(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := ct.reader().ReadBoxes(ctx, []BoxRef{{Name: "ab-box-a", ID: testID('a'), Pid: 1}})
	if err == nil {
		t.Error("a cancelled read must say so")
	}
}

func TestInspectBoxesParse(t *testing.T) {
	id1, id2 := testID('1'), testID('2')
	f := &fakeDocker{out: map[string]string{
		"inspect --type": "/ab-box-1 " + id1 + " 4242\n/ab-box-2 " + id2 + " 0\n",
	}}
	refs, err := inspectBoxes(context.Background(), f, []string{"ab-box-1", "ab-box-2"})
	if err != nil {
		t.Fatal(err)
	}
	want := []BoxRef{{Name: "ab-box-1", ID: id1, Pid: 4242}, {Name: "ab-box-2", ID: id2, Pid: 0}}
	if !reflect.DeepEqual(refs, want) {
		t.Errorf("refs %+v, want %+v", refs, want)
	}
	wantArgs := []string{"inspect", "--type", "container", "--format", "{{.Name}} {{.Id}} {{.State.Pid}}", "ab-box-1", "ab-box-2"}
	if len(f.calls) != 1 || !reflect.DeepEqual(f.calls[0], wantArgs) {
		t.Errorf("argv %v, want one call %v", f.calls, wantArgs)
	}
}

func TestInspectBoxesTimeout(t *testing.T) {
	var left time.Duration
	d := dockerFunc(func(ctx context.Context, args []string) (string, error) {
		dl, _ := ctx.Deadline()
		left = time.Until(dl)
		return "", nil
	})
	if _, err := inspectBoxes(context.Background(), d, []string{"ab-box-1"}); err != nil {
		t.Fatal(err)
	}
	if left <= 0 || left > 5*time.Second {
		t.Errorf("docker inspect deadline in %v, want within 5 s", left)
	}
}

func TestInspectBoxesRefuses(t *testing.T) {
	for _, names := range [][]string{
		{"ab-box-1", "--format=x"},
		{"ab-box-"},
		{"ab-box-XYZ"},
		{"other"},
		{"ab-box-1 ab-box-2"},
	} {
		f := &fakeDocker{}
		if _, err := inspectBoxes(context.Background(), f, names); err == nil {
			t.Errorf("%q: want a refusal", names)
		}
		if len(f.calls) != 0 {
			t.Errorf("%q: docker called %v", names, f.calls)
		}
	}
	f := &fakeDocker{}
	if refs, err := inspectBoxes(context.Background(), f, nil); err != nil || refs != nil || len(f.calls) != 0 {
		t.Errorf("no boxes: %v %v, calls %v", refs, err, f.calls)
	}
}

func TestInspectBoxesBadAnswer(t *testing.T) {
	id := testID('1')
	for name, out := range map[string]string{
		"short id":       "/ab-box-1 abc 4242\n",
		"pid not digits": "/ab-box-1 " + id + " -1\n",
		"missing field":  "/ab-box-1 " + id + "\n",
		"unasked box":    "/ab-box-9 " + id + " 1\n",
		"upper-case id":  "/ab-box-1 " + strings.ToUpper(testID('a')) + " 1\n",
	} {
		f := &fakeDocker{out: map[string]string{"inspect --type": out}}
		if _, err := inspectBoxes(context.Background(), f, []string{"ab-box-1"}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	f := &fakeDocker{err: map[string]error{"inspect --type": os.ErrPermission}}
	_, err := inspectBoxes(context.Background(), f, []string{"ab-box-1"})
	if err == nil || strings.Contains(err.Error(), "permission") {
		t.Errorf("docker's own error text must not pass through: %v", err)
	}
}

type dockerFunc func(ctx context.Context, args []string) (string, error)

func (f dockerFunc) Stdout(ctx context.Context, args []string) (string, error) { return f(ctx, args) }

func TestLinuxCgroupsReadsTheContainerScope(t *testing.T) {
	ct := newCgroupTree(t, true)
	id := testID('a')
	scope := "/system.slice/docker-" + id + ".scope"
	// The scope holds the box's real numbers; the init pid sits in a child
	// cgroup the box made, whose files say something else.
	for name, body := range cappedFiles() {
		ct.write(filepath.Join(ct.root, scope, name), body)
	}
	ct.box(100, scope+"/child", with(cappedFiles(), "memory.max", "max\n"))
	ct.box(200, "/docker/"+id, cappedFiles()) // cgroupfs driver: files at /docker/<id>
	ct.write(filepath.Join(ct.proc, "200", "cgroup"), "0::/docker/"+id+"/nested/deeper\n")
	ct.box(300, "/system.slice/docker-"+id+".scope.evil", cappedFiles())
	ct.box(400, "/docker/x"+id, cappedFiles())
	ct.box(500, "/docker/"+id+"x", cappedFiles())
	ct.box(600, "/system.slice/mydocker-"+id+".scope", cappedFiles())
	refs := []BoxRef{
		{Name: "ab-box-1", ID: id, Pid: 100},
		{Name: "ab-box-2", ID: id, Pid: 200},
		{Name: "ab-box-3", ID: id, Pid: 300},
		{Name: "ab-box-4", ID: id, Pid: 400},
		{Name: "ab-box-5", ID: id, Pid: 500},
		{Name: "ab-box-6", ID: id, Pid: 600},
	}
	got, _, err := ct.reader().ReadBoxes(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if r := got["ab-box-1"]; r.Unavailable != "" || r.Files["memory.max"] != cappedFiles()["memory.max"] {
		t.Errorf("init in a child cgroup: read %q (%q), want the scope's memory.max", r.Files["memory.max"], r.Unavailable)
	}
	if r := got["ab-box-2"]; r.Unavailable != "" || len(r.Files) != len(cappedFiles()) {
		t.Errorf("cgroupfs /docker/<id>/nested: %+v", r)
	}
	for _, n := range []string{"ab-box-3", "ab-box-4", "ab-box-5", "ab-box-6"} {
		if r := got[n]; r.Unavailable != unavailCgroupMismatch || r.Files != nil {
			t.Errorf("%s: id only inside a longer segment: %+v, want mismatch", n, r)
		}
	}
}

func TestLinuxCgroupsControllersUnreadable(t *testing.T) {
	// Root is a file, so stat of Root/cgroup.controllers fails with ENOTDIR:
	// an error, but not "the file is missing".
	ct := newCgroupTree(t, false)
	file := filepath.Join(ct.root, "not-a-dir")
	ct.write(file, "x")
	ref := []BoxRef{{Name: "ab-box-a", ID: testID('a'), Pid: 1}}
	got, _, err := LinuxCgroups{Proc: ct.proc, Root: file}.ReadBoxes(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got["ab-box-a"].Unavailable != unavailCgroupRead {
		t.Errorf("ENOTDIR: %q, want %q", got["ab-box-a"].Unavailable, unavailCgroupRead)
	}

	if os.Geteuid() == 0 {
		return // root reads through mode 000
	}
	locked := filepath.Join(ct.root, "locked")
	ct.write(filepath.Join(locked, "cgroup.controllers"), "memory\n")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	got, _, err = LinuxCgroups{Proc: ct.proc, Root: locked}.ReadBoxes(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if got["ab-box-a"].Unavailable != unavailCgroupRead {
		t.Errorf("EACCES: %q, want %q", got["ab-box-a"].Unavailable, unavailCgroupRead)
	}
}

func TestLinuxCgroupsSymlinkOutOfRoot(t *testing.T) {
	ct := newCgroupTree(t, true)
	id := testID('a')
	scope := "/system.slice/docker-" + id + ".scope"
	ct.box(100, scope, without(cappedFiles(), "memory.current"))
	outside := filepath.Join(t.TempDir(), "secret")
	ct.write(outside, "4242\n")
	if err := os.Symlink(outside, filepath.Join(ct.root, scope, "memory.current")); err != nil {
		t.Fatal(err)
	}
	got, _, err := ct.reader().ReadBoxes(context.Background(), []BoxRef{{Name: "ab-box-a", ID: id, Pid: 100}})
	if err != nil {
		t.Fatal(err)
	}
	r := got["ab-box-a"]
	if s, ok := r.Files["memory.current"]; ok {
		t.Errorf("a symlink out of the cgroup mount was followed: %q", s)
	}
	if _, why := statOf(BoxRef{Pid: 100}, r); why != unavailCgroupMem {
		t.Errorf("absent memory.current: %q, want %q", why, unavailCgroupMem)
	}
}
