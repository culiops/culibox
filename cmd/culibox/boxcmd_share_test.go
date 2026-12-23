package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/vmshares"
)

func shareArgs(action string, path string) cliArgs {
	return cliArgs{Cmd: "box", Sub: "share", ShareAction: action, SharePath: path}
}

// otherDir is a folder outside the test layer's home and data root.
func otherDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/var/tmp", "shr")
	if err != nil {
		d = t.TempDir()
	} else {
		t.Cleanup(func() { os.RemoveAll(d) })
	}
	r, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBoxShareAddRefusedPrintsReason(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	rc, out := runVM(t, l, shareArgs("add", "~/.ssh"))
	if rc != 1 || !strings.Contains(out, "refusing: ") || !strings.Contains(out, "holds keys and sockets") {
		t.Fatalf("add ~/.ssh = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") {
		t.Fatal("a share add must never touch the VM")
	}
}

func TestBoxShareListAddRmAreSavedNotApplied(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	dir := otherDir(t)
	rc, out := runVM(t, l, shareArgs("list", ""))
	if rc != 0 || !strings.Contains(out, "CuliBox data (") || !strings.Contains(out, "{boxstate}; ro: bundle, broker, ca, library-sessions, tools/store)") {
		t.Fatalf("list = %d:\n%s", rc, out)
	}
	rc, out = runVM(t, l, cliArgs{Cmd: "box", Sub: "share", ShareAction: "add", SharePath: dir, ReadOnly: true})
	if rc != 0 || !strings.Contains(out, "ro  "+dir) || !strings.Contains(out, "not applied yet: run `culibox box share apply` (restarts the box VM)") {
		t.Fatalf("add = %d:\n%s", rc, out)
	}
	list, _, err := vmshares.Load(l.dataDir)
	if err != nil || len(list) != 1 || list[0].Path != dir || list[0].Mode != vmshares.RO {
		t.Fatalf("saved list = %+v, %v", list, err)
	}
	rc, out = runVM(t, l, cliArgs{Cmd: "box", Sub: "share", ShareAction: "add", SharePath: filepath.Join(dir, "sub"), ReadOnly: true})
	if rc != 0 || !strings.Contains(out, "already covered by "+dir+"; nothing to add") {
		t.Fatalf("covered add = %d:\n%s", rc, out)
	}
	rc, out = runVM(t, l, shareArgs("list", ""))
	if rc != 0 || !strings.Contains(out, "changes not applied yet: run culibox box share apply") {
		t.Fatalf("list after add = %d:\n%s", rc, out)
	}
	rc, out = runVM(t, l, shareArgs("rm", dir))
	if rc != 0 || strings.Contains(out, "ro  "+dir) {
		t.Fatalf("rm = %d:\n%s", rc, out)
	}
	rc, out = runVM(t, l, shareArgs("rm", dir))
	if rc != 1 || !strings.Contains(out, "refusing: ") {
		t.Fatalf("rm of an unlisted folder = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") {
		t.Fatal("list, add and rm must never touch the VM")
	}
}

// pendingLayer is a running, set-up VM whose saved list differs from what it
// has applied, so an apply has something to do. Its fake mounts are what the
// applied list will mount.
func pendingLayer(t *testing.T) (*boxLayer, *fakeColima, *fakeDocker) {
	t.Helper()
	l, fc, d := applyLayer(t)
	dir := otherDir(t)
	if err := vmshares.Save(l.dataDir, []vmshares.Share{{Path: dir, Mode: vmshares.RW}}); err != nil {
		t.Fatal(err)
	}
	next := l.vm.Config()
	next.Shares = []vmshares.Share{{Path: dir, Mode: vmshares.RW}}
	var mb strings.Builder
	for i, m := range next.Mounts() {
		mode := "ro"
		if m.Writable {
			mode = "rw"
		}
		mb.WriteString("mount" + string(rune('a'+i)) + " " + m.Location + " virtiofs " + mode + ",relatime 0 0\n")
	}
	fc.mounts = mb.String()
	return l, fc, d
}

func TestBoxShareApplyRefusesLiveBoxesUnlessForced(t *testing.T) {
	l, fc, d := pendingLayer(t)
	d.set(t, "ps", "ab-box-1\trunning\t/Users/a/p\t2026-10-15 10:00:00 +0000 UTC\nab-box-2\texited\t/Users/a/q\t\n")
	rc, out := runVM(t, l, shareArgs("apply", ""))
	if rc != 1 || !strings.Contains(out, "refusing: 1 box(es) running") || !strings.Contains(out, "ab-box-1") {
		t.Fatalf("apply with a running box = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") {
		t.Fatal("a refused apply must not touch the VM")
	}
	a := shareArgs("apply", "")
	a.Force = true
	rc, out = runVM(t, l, a)
	if rc != 0 {
		t.Fatalf("forced apply = %d:\n%s", rc, out)
	}
	for _, want := range []string{"stop… done (", "start… done (", "check… done ("} {
		if !strings.Contains(out, want) {
			t.Errorf("apply output lacks %q:\n%s", want, out)
		}
	}
	stop, start := -1, -1
	for i, c := range fc.calls {
		switch {
		case strings.HasPrefix(c, "stop "):
			stop = i
		case strings.HasPrefix(c, "start "):
			start = i
		case strings.HasPrefix(c, "delete"):
			t.Fatal("an apply must never delete the VM")
		}
	}
	if stop < 0 || start < stop {
		t.Fatalf("want stop then start, calls = %v", fc.calls)
	}
}

func TestBoxShareApplyFailureIsPrinted(t *testing.T) {
	l, fc, _ := pendingLayer(t)
	fc.mounts = "" // the check after the start finds the folders missing
	a := shareArgs("apply", "")
	a.Force = true
	rc, out := runVM(t, l, a)
	if rc != 1 || !strings.Contains(out, "check… failed: ") || !strings.Contains(out, "detail: ") {
		t.Fatalf("failed apply = %d:\n%s", rc, out)
	}
}

func TestBoxSetupMountsOnlyDriftApplies(t *testing.T) {
	l, fc, d := pendingLayer(t)
	d.set(t, "image", "arm64|"+boximage.Hash()+"\n")
	d.set(t, "probe", blockedProbe)
	d.set(t, "context", "default\n")
	fc.running = true
	d.set(t, "ps", "ab-box-1\trunning\t/Users/a/p\t2026-10-15 10:00:00 +0000 UTC\n")
	// A running box: the same guard as share apply.
	rc, out := runVM(t, l, cliArgs{Sub: "setup"})
	if rc != 1 || !strings.Contains(out, "refusing: 1 box(es) running") {
		t.Fatalf("setup with a running box = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") || fc.called("delete") {
		t.Fatal("a refused setup must not touch the VM")
	}
	rc, out = runVM(t, l, cliArgs{Sub: "setup", Force: true})
	if rc != 0 {
		t.Fatalf("setup = %d:\n%s", rc, out)
	}
	if !fc.called("stop") || !fc.called("start") || fc.called("delete") {
		t.Fatalf("want stop and start, never delete: %v", fc.calls)
	}
	if k, err := l.vm.DriftKind(); err != nil || k != 0 {
		t.Fatalf("drift after setup = %v %v", k, err)
	}
}

func TestBoxShareOnLinux(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("the Linux refusal")
	}
	var buf bytes.Buffer
	rc := runBox(shareArgs("list", ""), config.Config{}, t.TempDir(), nil, &buf)
	if rc != 1 || !strings.Contains(buf.String(), "culibox box share: only on macOS, where boxes run in CuliBox's own VM") {
		t.Fatalf("share on Linux = %d:\n%s", rc, buf.String())
	}
}

func TestBoxShareApplyOfANotRunningVMNeedsForce(t *testing.T) {
	l, fc, _ := pendingLayer(t)
	fc.running = false
	rc, out := runVM(t, l, shareArgs("apply", ""))
	if rc != 1 || !strings.Contains(out, "refusing: the box VM reads as not running, so running boxes cannot be ruled out. Use -force.") {
		t.Fatalf("apply of a not-running VM = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") || fc.called("delete") {
		t.Fatalf("a refused apply must not touch the VM: %v", fc.calls)
	}
	a := shareArgs("apply", "")
	a.Force = true
	rc, out = runVM(t, l, a)
	if rc != 0 || !fc.called("start") || fc.called("delete") {
		t.Fatalf("forced apply = %d:\n%s\n%v", rc, out, fc.calls)
	}
}

func TestBoxSetupDriftOfANotRunningVMNeedsForce(t *testing.T) {
	l, fc, d := pendingLayer(t)
	d.set(t, "image", "arm64|"+boximage.Hash()+"\n")
	d.set(t, "probe", blockedProbe)
	d.set(t, "context", "default\n")
	fc.running = false
	rc, out := runVM(t, l, cliArgs{Sub: "setup"})
	if rc != 1 || !strings.Contains(out, "refusing: the box VM reads as not running") {
		t.Fatalf("setup drift of a not-running VM = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") || fc.called("delete") {
		t.Fatalf("a refused setup must not touch the VM: %v", fc.calls)
	}
	rc, out = runVM(t, l, cliArgs{Sub: "setup", Force: true})
	if rc != 0 || !fc.called("start") || fc.called("delete") {
		t.Fatalf("forced setup = %d:\n%s\n%v", rc, out, fc.calls)
	}
}

// The list holds symlink-resolved paths; rm of a symlink to a listed folder works.
func TestBoxShareRmFallsBackToTheResolvedPath(t *testing.T) {
	l, _, _ := darwinLayer(t, false)
	dir := otherDir(t)
	if rc, out := runVM(t, l, shareArgs("add", dir)); rc != 0 {
		t.Fatalf("add = %d:\n%s", rc, out)
	}
	link := filepath.Join(otherDir(t), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	rc, out := runVM(t, l, shareArgs("rm", link))
	if rc != 0 {
		t.Fatalf("rm via symlink = %d:\n%s", rc, out)
	}
	if list, _, err := vmshares.Load(l.dataDir); err != nil || len(list) != 0 {
		t.Fatalf("list after rm = %+v, %v", list, err)
	}
}

// A stop that fails leaves the VM running the old list, which is also the saved list: the web forgets that failure at once,
// the CLI must still print it and exit 1.
func TestBoxShareApplyStopFailureWithUnchangedListStillFails(t *testing.T) {
	l, fc, _ := applyLayer(t)
	fc.failStop = true
	a := shareArgs("apply", "")
	a.Force = true
	rc, out := runVM(t, l, a)
	if rc != 1 || !strings.Contains(out, "stop… failed: ") {
		t.Fatalf("stop failure = %d:\n%s", rc, out)
	}
}

// A folder CuliBox reads its own config from can never be shared, whichever way
// the share is asked for.
func TestBoxShareAddRefusesCuliBoxConfigDir(t *testing.T) {
	l, fc, _ := darwinLayer(t, false)
	cfgDir := otherDir(t)
	l.protected = []box.ProtectedDir{box.ConfigDirProtected(cfgDir)}
	rc, out := runVM(t, l, shareArgs("add", cfgDir))
	if rc != 1 || !strings.Contains(out, "holds CuliBox's config directory, so it can never be shared with the box VM.") {
		t.Fatalf("add config dir = %d:\n%s", rc, out)
	}
	if list, _, _ := vmshares.Load(l.dataDir); len(list) != 0 || fc.called("stop") {
		t.Fatalf("a refused add must save nothing: %+v", list)
	}
}

// S4: while another agent-box holds the apply lock, the CLI refuses with a
// `refusing:` line and touches nothing.
func TestBoxShareApplyRefusedWhileAnotherProcessApplies(t *testing.T) {
	l, fc, _ := pendingLayer(t)
	f, err := os.OpenFile(l.vm.Config().ApplyLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	a := shareArgs("apply", "")
	a.Force = true
	rc, out := runVM(t, l, a)
	if rc != 1 || !strings.Contains(out, "refusing: another CuliBox is applying the box VM's folder list; try again when it finishes") {
		t.Fatalf("apply under another's lock = %d:\n%s", rc, out)
	}
	if fc.called("stop") || fc.called("start") {
		t.Fatal("a refused apply must not touch the VM")
	}
}

// M7: an interrupted apply may leave the VM stopped, and a stopped VM needs
// -force to apply, so the hint names it.
func TestBoxShareApplyInterruptHintNamesForce(t *testing.T) {
	f := newSvcFixture(t)
	f.ctl.hold = make(chan struct{})
	s := f.svc(t)
	defer func() { close(f.ctl.hold); waitJob(t, s) }() // the job logs; let it end inside the test
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if rc := applyShares(ctx, true, s, nil, &out); rc != 1 {
		t.Fatalf("rc = %d:\n%s", rc, out.String())
	}
	if !strings.Contains(out.String(), "run `culibox box share apply -force` to finish") {
		t.Fatalf("output:\n%s", out.String())
	}
}
