package health

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/boxvm"
)

// scriptBox is what the colima script prints for a box whose files it read.
func scriptBox(id string, f cgroupFiles) string {
	var b strings.Builder
	b.WriteString("box " + id + " begin\n")
	for _, n := range cgroupFileNames {
		if body, ok := f[n]; ok {
			b.WriteString("file " + n + "\n" + body)
		}
	}
	b.WriteString("box " + id + " end\n")
	return b.String()
}

const scriptVMTail = "nproc 4\n" +
	"MemTotal:        8000000 kB\n" +
	"MemAvailable:    6000000 kB\n" +
	"df 62725623808 50000000000\n" +
	"done\n"

func TestParseVMScript(t *testing.T) {
	idA, idB := testID('a'), testID('b')
	out := "WARN[0000] colima chatter before the answer\n" +
		scriptBox(idA, cappedFiles()) +
		"box " + idB + " mismatch\n" +
		scriptVMTail +
		"time=\"...\" level=warning msg=\"chatter after\"\n"
	boxes, vm := parseVMScript(out)
	if len(boxes) != 2 {
		t.Fatalf("boxes = %+v", boxes)
	}
	if !reflect.DeepEqual(boxes[idA], BoxRead{Files: cappedFiles()}) {
		t.Errorf("box A files = %#v\nwant %#v", boxes[idA].Files, cappedFiles())
	}
	if st, why := parseCgroup(boxes[idA].Files); why != "" || st.MemCurrent != 1<<30 || *st.MemMax != 2<<30 || *st.PSIFull60 != 50 || *st.CPUCap != 2 {
		t.Errorf("box A parses to %+v (%q)", st, why)
	}
	if boxes[idB].Unavailable != unavailCgroupMismatch {
		t.Errorf("box B = %+v, want %q", boxes[idB], unavailCgroupMismatch)
	}
	want := VMRead{Cores: 4, MemTotal: 8000000 * 1024, MemAvailable: 6000000 * 1024, DiskTotal: 62725623808, DiskFree: 50000000000}
	if vm == nil || *vm != want {
		t.Errorf("vm = %+v, want %+v", vm, want)
	}
}

func TestParseVMScriptGone(t *testing.T) {
	id := testID('c')
	boxes, _ := parseVMScript("box " + id + " gone\n" + scriptVMTail)
	if boxes[id].Unavailable != unavailNotRunning {
		t.Errorf("gone = %+v, want %q", boxes[id], unavailNotRunning)
	}
}

func TestParseVMScriptWhyNoFiles(t *testing.T) {
	idA, idB := testID('a'), testID('b')
	boxes, _ := parseVMScript("box " + idA + " unreadable\nbox " + idB + " nov2\n" + scriptVMTail)
	if boxes[idA].Unavailable != unavailCgroupRead {
		t.Errorf("unreadable = %+v, want %q", boxes[idA], unavailCgroupRead)
	}
	if boxes[idB].Unavailable != unavailCgroupV1 {
		t.Errorf("no 0:: line = %+v, want %q", boxes[idB], unavailCgroupV1)
	}
}

func TestParseVMScriptCgroupV1(t *testing.T) {
	idA, idB := testID('a'), testID('b')
	boxes, vm := parseVMScript("cgroupv1\n" + scriptBox(idA, cappedFiles()) + "box " + idB + " mismatch\n" + scriptVMTail)
	for _, id := range []string{idA, idB} {
		if boxes[id].Unavailable != unavailCgroupV1 || boxes[id].Files != nil {
			t.Errorf("%s = %+v, want %q", id[:1], boxes[id], unavailCgroupV1)
		}
	}
	if vm == nil || vm.Unavailable != "" || vm.Cores != 4 {
		t.Errorf("the VM's own numbers do not need cgroup v2: %+v", vm)
	}
}

func TestParseVMScriptIncomplete(t *testing.T) {
	idA, idB := testID('a'), testID('b')
	for name, out := range map[string]string{
		"empty":            "",
		"chatter only":     "WARN something\n",
		"cut inside a box": "box " + idA + " begin\nfile memory.current\n123\n",
		"cut before done":  scriptBox(idA, cappedFiles()) + "box " + idB + " gone\nnproc 4\nMemTotal: 1 kB\n",
		"done not alone":   scriptBox(idA, cappedFiles()) + "nproc 4\nMemTotal: 1 kB\nMemAvailable: 1 kB\ndone x\n",
	} {
		t.Run(name, func(t *testing.T) {
			boxes, vm := parseVMScript(out)
			if vm == nil || vm.Unavailable != unavailVMIncomplete {
				t.Errorf("vm = %+v, want %q", vm, unavailVMIncomplete)
			}
			if vm != nil && (vm.Cores != 0 || vm.MemTotal != 0 || vm.DiskFree != 0) {
				t.Errorf("an incomplete answer must carry no numbers: %+v", vm)
			}
			for id, b := range boxes {
				if b.Unavailable != unavailVMIncomplete || b.Files != nil {
					t.Errorf("%s = %+v, want %q", id[:1], b, unavailVMIncomplete)
				}
			}
		})
	}
}

func TestParseVMScriptMissingVMNumbers(t *testing.T) {
	for name, c := range map[string]struct{ out, why string }{
		"no nproc":        {"MemTotal: 2 kB\nMemAvailable: 1 kB\ndf 10 5\ndone\n", unavailVMRead},
		"no MemAvailable": {"nproc 2\nMemTotal: 2 kB\ndf 10 5\ndone\n", unavailVMRead},
		"bad nproc":       {"nproc x\nMemTotal: 2 kB\nMemAvailable: 1 kB\ndf 10 5\ndone\n", unavailVMRead},
		"bad meminfo":     {"nproc 2\nMemTotal: 2 MB\nMemAvailable: 1 kB\ndf 10 5\ndone\n", unavailVMRead},
	} {
		t.Run(name, func(t *testing.T) {
			_, vm := parseVMScript(c.out)
			if vm == nil || vm.Unavailable != c.why || vm.Cores != 0 || vm.MemTotal != 0 {
				t.Errorf("vm = %+v, want %q and no numbers", vm, c.why)
			}
		})
	}
	// No df line (no docker root in the VM): memory stays, the disk says why.
	_, vm := parseVMScript("nproc 2\nMemTotal: 2 kB\nMemAvailable: 1 kB\ndone\n")
	if vm == nil || vm.Unavailable != "" || vm.MemTotal != 2048 || vm.DiskUnavailable != unavailVMDisk || vm.DiskTotal != 0 {
		t.Errorf("vm without df = %+v", vm)
	}
	_, vm = parseVMScript("nproc 2\nMemTotal: 2 kB\nMemAvailable: 1 kB\ndf 10 x\ndone\n")
	if vm == nil || vm.DiskUnavailable != unavailVMDisk {
		t.Errorf("vm with a bad df = %+v", vm)
	}
}

// fakeScripter records what VMCgroups asked the VM.
type fakeScripter struct {
	calls    int
	refs     []boxvm.CgroupRef
	deadline time.Duration
	out      string
	err      error
}

func (f *fakeScripter) BoxCgroups(ctx context.Context, refs []boxvm.CgroupRef) (string, error) {
	f.calls++
	f.refs = refs
	if d, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(d)
	}
	return f.out, f.err
}

func gateSays(s string) *VMGate {
	return NewVMGate(func(context.Context) string { return s })
}

func TestVMCgroupsStoppedNeverRuns(t *testing.T) {
	for state, why := range map[string]string{"stopped": unavailVMStopped, "": unavailVMUnknown, "starting": unavailVMUnknown} {
		t.Run(state, func(t *testing.T) {
			sc := &fakeScripter{out: scriptVMTail}
			r := VMCgroups{Script: sc, Gate: gateSays(state), MemConfigured: 6 << 30}
			refs := []BoxRef{{Name: "ab-box-a", ID: testID('a'), Pid: 10}, {Name: "ab-box-b", ID: testID('b'), Pid: 11}}
			boxes, vm, err := r.ReadBoxes(context.Background(), refs)
			if err != nil {
				t.Fatal(err)
			}
			if sc.calls != 0 {
				t.Fatalf("a VM that is not known to run must never be asked (calls=%d)", sc.calls)
			}
			if len(boxes) != 2 || boxes["ab-box-a"].Unavailable != why || boxes["ab-box-b"].Unavailable != why {
				t.Errorf("boxes = %+v, want %q", boxes, why)
			}
			if vm == nil || vm.Unavailable != why || vm.MemConfigured != 6<<30 {
				t.Errorf("vm = %+v, want %q with the configured size", vm, why)
			}
		})
	}
}

// A VMCgroups wired without a gate never runs colima ssh: an unguarded call
// could meet a stopped VM.
func TestVMCgroupsNilGateNeverRuns(t *testing.T) {
	sc := &fakeScripter{out: scriptVMTail}
	refs := []BoxRef{{Name: "ab-box-a", ID: testID('a'), Pid: 10}}
	boxes, vm, err := VMCgroups{Script: sc}.ReadBoxes(context.Background(), refs)
	if err != nil || sc.calls != 0 {
		t.Fatalf("err=%v calls=%d, want no call", err, sc.calls)
	}
	if boxes["ab-box-a"].Unavailable != unavailVMUnknown || vm == nil || vm.Unavailable != unavailVMUnknown {
		t.Errorf("boxes=%+v vm=%+v, want %q", boxes, vm, unavailVMUnknown)
	}
}

func TestVMCgroupsReadsByName(t *testing.T) {
	idA, idB, idC, idD := testID('a'), testID('b'), testID('c'), testID('d')
	sc := &fakeScripter{out: "chatter\n" + scriptBox(idA, cappedFiles()) + "box " + idB + " gone\n" + scriptVMTail}
	r := VMCgroups{Script: sc, Gate: gateSays("running"), MemConfigured: 6 << 30}
	refs := []BoxRef{
		{Name: "ab-box-a", ID: idA, Pid: 10},
		{Name: "ab-box-b", ID: idB, Pid: 11},
		{Name: "ab-box-c", ID: idC, Pid: 0},     // not running: never sent
		{Name: "ab-box-d", ID: idD, Pid: 12},    // asked, but the answer skips it
		{Name: "ab-box-e", ID: "../x", Pid: 13}, // not an id: never sent
	}
	boxes, vm, err := r.ReadBoxes(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if sc.calls != 1 {
		t.Fatalf("want one script for every box, got %d", sc.calls)
	}
	if want := []boxvm.CgroupRef{{Pid: 10, ID: idA}, {Pid: 11, ID: idB}, {Pid: 12, ID: idD}}; !reflect.DeepEqual(sc.refs, want) {
		t.Errorf("asked %+v, want %+v", sc.refs, want)
	}
	if sc.deadline <= 0 || sc.deadline > colimaSSHTimeout {
		t.Errorf("colima ssh deadline %v, want bounded by %v", sc.deadline, colimaSSHTimeout)
	}
	want := map[string]BoxRead{
		"ab-box-a": {Files: cappedFiles()},
		"ab-box-b": {Unavailable: unavailNotRunning},
		"ab-box-c": {Unavailable: unavailNotRunning},
		"ab-box-d": {Unavailable: unavailVMIncomplete},
		"ab-box-e": {Unavailable: unavailCgroupMismatch},
	}
	if !reflect.DeepEqual(boxes, want) {
		t.Errorf("boxes =\n%+v\nwant\n%+v", boxes, want)
	}
	if vm == nil || vm.Cores != 4 || vm.MemConfigured != 6<<30 || vm.DiskFree != 50000000000 {
		t.Errorf("vm = %+v", vm)
	}
}

// No box: the script still runs, for the VM's own numbers.
func TestVMCgroupsNoBoxes(t *testing.T) {
	sc := &fakeScripter{out: scriptVMTail}
	boxes, vm, err := VMCgroups{Script: sc, Gate: gateSays("running")}.ReadBoxes(context.Background(), nil)
	if err != nil || sc.calls != 1 || len(sc.refs) != 0 || len(boxes) != 0 {
		t.Fatalf("calls=%d refs=%v boxes=%v err=%v", sc.calls, sc.refs, boxes, err)
	}
	if vm == nil || vm.Cores != 4 || vm.Unavailable != "" {
		t.Errorf("vm = %+v", vm)
	}
}

func TestVMCgroupsFailures(t *testing.T) {
	ref := []BoxRef{{Name: "ab-box-a", ID: testID('a'), Pid: 10}}
	for name, c := range map[string]struct {
		sc  *fakeScripter
		why string
	}{
		"ssh error, its text never passed on": {&fakeScripter{out: "/Users/me/secret", err: errors.New("exit 255: /Users/me/secret")}, unavailVMNoAnswer},
		"no done":                             {&fakeScripter{out: scriptBox(testID('a'), cappedFiles())}, unavailVMIncomplete},
	} {
		t.Run(name, func(t *testing.T) {
			boxes, vm, err := VMCgroups{Script: c.sc, Gate: gateSays("running")}.ReadBoxes(context.Background(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(boxes["ab-box-a"], BoxRead{Unavailable: c.why}) || vm == nil || vm.Unavailable != c.why {
				t.Errorf("boxes=%+v vm=%+v, want %q", boxes, vm, c.why)
			}
		})
	}
	t.Run("cgroupv1", func(t *testing.T) {
		sc := &fakeScripter{out: "cgroupv1\n" + scriptBox(testID('a'), cappedFiles()) + scriptVMTail}
		boxes, vm, _ := VMCgroups{Script: sc, Gate: gateSays("running")}.ReadBoxes(context.Background(), ref)
		if !reflect.DeepEqual(boxes["ab-box-a"], BoxRead{Unavailable: unavailCgroupV1}) || vm == nil || vm.Unavailable != "" {
			t.Errorf("boxes=%+v vm=%+v", boxes, vm)
		}
	})
	t.Run("cancelled before the call", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		sc := &fakeScripter{out: scriptVMTail}
		if _, _, err := (VMCgroups{Script: sc, Gate: gateSays("running")}).ReadBoxes(ctx, ref); err == nil || sc.calls != 0 {
			t.Errorf("err=%v calls=%d", err, sc.calls)
		}
	})
}

var _ VMScripter = (*boxvm.VM)(nil)

func TestVMOf(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if vmOf(nil, at) != nil {
		t.Error("no read, no VM")
	}
	got := vmOf(&VMRead{Cores: 4, MemTotal: 8 << 30, MemAvailable: 6 << 30, DiskTotal: 100, DiskFree: 40, MemConfigured: 8 << 30}, at)
	want := &VM{At: at, MemConfigured: 8 << 30, MemUsed: 2 << 30, DiskTotal: 100, DiskFree: 40}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("vmOf = %+v, want %+v", got, want)
	}
	got = vmOf(&VMRead{MemConfigured: 8 << 30, Unavailable: unavailVMStopped}, at)
	if *got != (VM{At: at, MemConfigured: 8 << 30, Unavailable: unavailVMStopped}) {
		t.Errorf("stopped = %+v", got)
	}
	got = vmOf(&VMRead{Cores: 1, MemTotal: 2, MemAvailable: 1, DiskUnavailable: unavailVMDisk}, at)
	if got.DiskUnavailable != unavailVMDisk || got.MemUsed != 1 {
		t.Errorf("no disk = %+v", got)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"at":`, `"mem_configured":`, `"mem_used":`, `"disk_total":`, `"disk_free":`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("json %s lacks %s", b, k)
		}
	}
	if strings.Contains(string(b), "unavailable") {
		t.Errorf("json %s carries an empty reason", b)
	}
}

// memory.stat has a "file <bytes>" line, the same shape as the script's
// "file <name>" marker: it stays content, since a byte count is never one of
// cgroupFileNames, and inactive_file reaches the at-cap working set.
func TestParseVMScriptMemoryStatFileLine(t *testing.T) {
	id := testID('a')
	f := with(cappedFiles(), "memory.stat", "anon 1000\nfile 536870912\ninactive_file 4096\nactive_file 10\n")
	boxes, _ := parseVMScript(scriptBox(id, f) + scriptVMTail)
	if !reflect.DeepEqual(boxes[id], BoxRead{Files: f}) {
		t.Fatalf("files = %#v\nwant %#v", boxes[id].Files, f)
	}
	if st, why := parseCgroup(boxes[id].Files); why != "" || st.InactiveFile != 4096 {
		t.Fatalf("parses to inactive_file %d (%q), want 4096", st.InactiveFile, why)
	}
}
