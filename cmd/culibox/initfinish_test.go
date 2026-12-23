package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/vmshares"
)

func TestLineDiff(t *testing.T) {
	d := lineDiff([]byte("a\nb\nc\n"), []byte("a\nx\nc\n"))
	for _, w := range []string{"-b\n", "+x\n", " a\n", " c\n"} {
		if !strings.Contains(d, w) {
			t.Errorf("diff lacks %q:\n%s", w, d)
		}
	}
	if strings.Contains(d, "-a") || strings.Contains(d, "+a") || strings.Contains(d, "-c") {
		t.Errorf("an unchanged line is marked as changed:\n%s", d)
	}
	if strings.Index(d, "-b") > strings.Index(d, "+x") {
		t.Errorf("the removal must come before the addition:\n%s", d)
	}
}

func TestLineDiffElidesFarContext(t *testing.T) {
	var before, after strings.Builder
	for i := 0; i < 20; i++ {
		line := string(rune('a'+i)) + "\n"
		before.WriteString(line)
		if i == 10 {
			line = "X\n"
		}
		after.WriteString(line)
	}
	d := lineDiff([]byte(before.String()), []byte(after.String()))
	if !strings.Contains(d, "-k\n") || !strings.Contains(d, "+X\n") {
		t.Fatalf("diff lacks the change:\n%s", d)
	}
	if strings.Contains(d, " a\n") || strings.Contains(d, " t\n") {
		t.Fatalf("lines far from the change must be left out:\n%s", d)
	}
	if !strings.Contains(d, " h\n") || !strings.Contains(d, " n\n") {
		t.Fatalf("three lines of context on each side:\n%s", d)
	}
}

// cfgStep runs step 5 against target with the answers in in.
func cfgStep(target, in string, e config.InitEdit) (bool, string) {
	var out bytes.Buffer
	ok := initConfigStep(newTestUI(in, &out), target, e)
	return ok, out.String()
}

func TestConfigStepNewFile(t *testing.T) {
	target := filepath.Join(t.TempDir(), "root", "config.json")
	ok, out := cfgStep(target, "\n", config.InitEdit{DefaultCwd: "/w/proj", Account: "claude-box"})
	if !ok {
		t.Fatalf("step stopped: %s", out)
	}
	fi, err := os.Stat(target)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config %v %v", fi, err)
	}
	b, _ := os.ReadFile(target)
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.Contains(out, line) {
			t.Errorf("output lacks the file line %q:\n%s", line, out)
		}
	}
	for _, w := range []string{"Write " + target + "? [Y/n]", `"default_cwd": "/w/proj"`, `"account": "claude-box"`, "  done"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if _, err := config.Load(target); err != nil {
		t.Fatalf("written config does not load: %v", err)
	}
}

func TestConfigStepNewFileNoStops(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	ok, out := cfgStep(target, "n\n", config.InitEdit{DefaultCwd: "/w/proj"})
	if ok || !strings.Contains(out, "stopped:") || !strings.Contains(out, target) {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a no must write nothing: %v", err)
	}
}

const existingCfg = `{"bind_addr": "127.0.0.1:8899", "zeta": {"keep": [1, 2]},
  "agents": [{"name": "claude", "bin": "claude"}]}
`

func TestConfigStepExistingNoChangesNothing(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(target, []byte(existingCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, out := cfgStep(target, "\n", config.InitEdit{DefaultCwd: "/w/proj"})
	if ok || !strings.Contains(out, "stopped:") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	if b, _ := os.ReadFile(target); string(b) != existingCfg {
		t.Fatalf("file changed:\n%s", b)
	}
	for _, w := range []string{"Apply? [y/N]", `+  "default_cwd": "/w/proj",`, "sorted"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func TestConfigStepExistingYesWrites(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(target, []byte(existingCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, out := cfgStep(target, "y\n", config.InitEdit{DefaultCwd: "/w/proj"})
	if !ok || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	c, err := config.Load(target)
	if err != nil || c.DefaultCwd != "/w/proj" || c.DefaultRuntime != config.RuntimeBox {
		t.Fatalf("config %+v %v", c, err)
	}
	b, _ := os.ReadFile(target)
	if !strings.Contains(string(b), `"keep": [`) {
		t.Fatalf("an unknown key was lost:\n%s", b)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestConfigStepIdentical(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	e := config.InitEdit{DefaultCwd: "/w/proj", Account: "claude-box"}
	plan, _, err := config.PlanInitWrite(nil, e)
	if err != nil {
		t.Fatal(err)
	}
	// Same content, different layout: normalized it is identical.
	var unsorted bytes.Buffer
	unsorted.WriteString(strings.ReplaceAll(string(plan), "\n  ", "\n    "))
	if err := os.WriteFile(target, unsorted.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(target, past, past); err != nil {
		t.Fatal(err)
	}
	ok, out := cfgStep(target, "", e)
	if !ok || !strings.Contains(out, "already done:") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	if strings.Contains(out, "?") {
		t.Fatalf("nothing to change must ask nothing: %s", out)
	}
	fi, _ := os.Stat(target)
	if !fi.ModTime().Equal(past) {
		t.Fatalf("file was rewritten: mtime %v", fi.ModTime())
	}
	if b, _ := os.ReadFile(target); !bytes.Equal(b, unsorted.Bytes()) {
		t.Fatal("file changed")
	}
}

func TestConfigStepReportsAgentOnAnotherAccount(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"bind_addr": "127.0.0.1:8899", "agents": [{"name": "work", "bin": "claude", "account": "other"}]}`
	if err := os.WriteFile(target, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	_, out := cfgStep(target, "n\n", config.InitEdit{DefaultCwd: "/w/proj", Account: "claude-box"})
	if !strings.Contains(out, "work") || !strings.Contains(out, "another account") {
		t.Fatalf("the skipped agent must be named: %s", out)
	}
}

func TestConfigStepRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(existingCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "config.json")
	if err := os.Symlink(real, target); err != nil {
		t.Fatal(err)
	}
	ok, out := cfgStep(target, "y\n", config.InitEdit{DefaultCwd: "/w/proj"})
	if ok || !strings.Contains(out, "stopped:") || !strings.Contains(out, "symlink") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	if b, _ := os.ReadFile(real); string(b) != existingCfg {
		t.Fatal("the link target was changed")
	}
	if fi, _ := os.Lstat(target); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced")
	}
}

func TestConfigStepBrokenFileStops(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(target, []byte("[1]"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, out := cfgStep(target, "y\n", config.InitEdit{DefaultCwd: "/w/proj"})
	if ok || !strings.Contains(out, "stopped:") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
}

func TestInitLinkLeavesAnotherAccount(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(target, []byte(`{"bind_addr":"127.0.0.1:8899","agents":[{"name":"claude","bin":"claude","account":"work"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(target)
	for _, storedNow := range []bool{true, false} {
		var out bytes.Buffer
		if !initLinkAccount(newTestUI("y\n", &out), target, "claude-box", storedNow) {
			t.Fatal(out.String())
		}
		after, _ := os.ReadFile(target)
		s := out.String()
		if !bytes.Equal(before, after) || !strings.Contains(s, "agent claude is linked to another account; init leaves it as it is") || strings.Contains(s, "now signs in") || strings.Contains(s, "Link the") {
			t.Fatalf("storedNow=%v: %s\n%s", storedNow, after, s)
		}
	}
}

func TestInitLinkRefusesASymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	cfg := `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"claude","bin":"claude"}]}`
	if err := os.WriteFile(real, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "config.json")
	if err := os.Symlink(real, target); err != nil {
		t.Fatal(err)
	}
	// With a kept token the user is never asked first: a yes would fail anyway.
	for _, storedNow := range []bool{true, false} {
		var out bytes.Buffer
		if initLinkAccount(newTestUI("y\n", &out), target, "claude-box", storedNow) {
			t.Fatalf("a symlink target must stop: %s", out.String())
		}
		s := out.String()
		if !strings.Contains(s, "stopped: the token is stored as account claude-box, but "+target+" is a symlink and init never writes through one; run culibox init -config <the real file>, or add \"account\": \"claude-box\" to the claude agent by hand") ||
			strings.Contains(s, "now signs in") || strings.Contains(s, "Link the") || strings.Contains(s, "run culibox init again") {
			t.Fatalf("storedNow=%v: %s", storedNow, s)
		}
		if b, _ := os.ReadFile(real); string(b) != cfg {
			t.Fatal("the link target was changed")
		}
		if fi, _ := os.Lstat(target); fi.Mode()&os.ModeSymlink == 0 {
			t.Fatal("the link was replaced")
		}
	}
}

// A profile that is not named claude is called by its own name, in the
// question and in the line printed after the write.
func TestInitLinkSingularNamesTheOneProfile(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(target, []byte(`{"bind_addr":"127.0.0.1:8899","agents":[{"name":"ops","bin":"/opt/claude"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !initLinkAccount(newTestUI("y\n", &out), target, "claude-box", false) {
		t.Fatal(out.String())
	}
	s := out.String()
	if !strings.Contains(s, "Link the ops profile to account claude-box? [y/N]") || !strings.Contains(s, "the ops profile now signs in with it") || strings.Contains(s, "profiles ops") {
		t.Fatal(s)
	}
}

func TestInitLinkStoredNowLinksSilently(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(target, []byte(`{"bind_addr":"127.0.0.1:8899","default_cwd":"/w","agents":[{"name":"claude","bin":"claude"},{"name":"other","bin":"codex"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !initLinkAccount(newTestUI("", &out), target, "claude-box", true) {
		t.Fatal(out.String())
	}
	c, err := config.Load(target)
	if err != nil || c.DefaultCwd != "/w" || len(c.Agents) != 2 || c.Agents[0].Account != "claude-box" || c.Agents[1].Account != "" {
		t.Fatalf("%+v %v", c, err)
	}
	if strings.TrimSpace(out.String()) != "account claude-box holds the token; the claude profile now signs in with it (on Host too)" {
		t.Fatalf("out=%q", out.String())
	}
	// Run again: already linked, nothing to say, nothing written.
	before, _ := os.ReadFile(target)
	out.Reset()
	for _, storedNow := range []bool{true, false} {
		if !initLinkAccount(newTestUI("", &out), target, "claude-box", storedNow) || out.Len() != 0 {
			t.Fatalf("already linked must be silent: %q", out.String())
		}
	}
	if after, _ := os.ReadFile(target); !bytes.Equal(before, after) {
		t.Fatal("already linked must not write")
	}
}

func TestInitLinkKeptTokenEOFIsNo(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"claude","bin":"claude"}]}`
	if err := os.WriteFile(target, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !initLinkAccount(newTestUI("", &out), target, "claude-box", false) {
		t.Fatalf("a no is never a stop: %s", out.String())
	}
	s := out.String()
	if b, _ := os.ReadFile(target); string(b) != cfg {
		t.Fatalf("end of input must not link: %s", b)
	}
	for _, w := range []string{target, `"account": "claude-box"`, "Link the claude profile to account claude-box? [y/N]", "init leaves " + target + " as it is"} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q in:\n%s", w, s)
		}
	}
}

func TestInitLinkNoClaudeAgent(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"other","bin":"codex"}]}`
	if err := os.WriteFile(target, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !initLinkAccount(newTestUI("", &out), target, "claude-box", true) {
		t.Fatal(out.String())
	}
	if b, _ := os.ReadFile(target); string(b) != cfg {
		t.Fatalf("no claude agent: nothing to write: %s", b)
	}
	if want := target + " has no claude agent; in New session, pick the claude-box account"; !strings.Contains(out.String(), want) {
		t.Fatalf("out=%s", out.String())
	}
}

func TestInitLinkedLine(t *testing.T) {
	if got := initLinkedLine("claude-box", []string{"claude"}); got != "account claude-box holds the token; the claude profile now signs in with it (on Host too)" {
		t.Error(got)
	}
	if got := initLinkedLine("claude-box", []string{"claude", "claude2"}); got != "account claude-box holds the token; the profiles claude, claude2 now sign in with it (on Host too)" {
		t.Error(got)
	}
}

// boxFake records the order of box setup, share and apply calls, and models
// the VM the way the real code behaves: box setup boots a new VM with the
// folder list as it is then, starts a stopped one, and (like boxSetupVM) cannot
// apply a changed list to a VM that is not running; `box share apply` refuses
// while the VM is stopped or a box runs. A folder added after the VM booted
// stays pending until an apply succeeds.
type boxFake struct {
	ready        bool
	vmUp         bool // a VM that was set up before this run
	stopped      bool // ...and is not running now (a reboot, `box stop`)
	boxesRunning bool
	setupRC      int
	covered      string // the folder that already covers the workspace
	addErr       error
	stateErr     error
	unapplied    bool // the list is pending on a set-up VM even for a covered folder
	// startAtCheck: the Nth vmStopped read finds the VM started (`culibox serve`
	// booted it for a boxed spawn while init waited at a prompt), with a box when
	// boxesRunning.
	startAtCheck int
	checks       int
	calls        []string

	listed  bool // the workspace is in the saved list
	applied bool // the VM's colima.yaml has it
	running bool

	// The folder private copies go in (#383), copyPath: copyHad = listed and
	// applied by an earlier run; copyErr = its add fails; copyDirs counts the
	// calls that would create it on disk.
	copyHad                 bool
	copyErr                 error
	copyListed, copyApplied bool
	copyDirs                int
}

const copyPath = "/h/box-clones"

func (f *boxFake) apply(d *initDeps) {
	f.listed = f.covered != ""
	f.applied = f.listed && f.vmUp && !f.unapplied // a covered folder was applied by the earlier setup
	f.running = f.vmUp && !f.stopped
	f.copyListed = f.copyHad
	f.copyApplied = f.copyHad && f.vmUp
	drift := func() bool { return f.listed != f.applied || f.copyListed != f.copyApplied }
	d.copyParent = func() (string, error) {
		f.copyDirs++
		return copyPath, nil
	}
	d.copyAdd = func(_ config.Config, _ []string, _, path string) (string, error) {
		f.calls = append(f.calls, "copy "+path)
		switch {
		case f.copyErr != nil:
			return "", f.copyErr
		case f.copyListed:
			return path, nil
		}
		f.copyListed = true
		return "", nil
	}
	d.boxReady = func(config.Config, []string, string) bool { return f.ready }
	d.vmSetUp = func(config.Config, string) bool { return f.vmUp }
	d.boxSetup = func(_ config.Config, _ []string, w io.Writer) int {
		f.calls = append(f.calls, "setup")
		io.WriteString(w, "PASS image: fake\n")
		if f.setupRC != 0 {
			return f.setupRC
		}
		switch {
		case !f.vmUp:
			f.applied, f.copyApplied = f.listed, f.copyListed // the first boot has the list as it is now
		case drift() && !f.running:
			io.WriteString(w, "refusing: the box VM reads as not running. Use -force.\n")
			return 1
		case drift() && f.boxesRunning:
			io.WriteString(w, "refusing: 1 box(es) running. Use -force.\n")
			return 1
		case drift():
			f.calls = append(f.calls, "setup-restart")
			f.applied, f.copyApplied = f.listed, f.copyListed // the drift path: a stop and start
		}
		f.vmUp, f.running = true, true
		return 0
	}
	d.shareAdd = func(_ config.Config, _ []string, _, path string) (string, error) {
		f.calls = append(f.calls, "share "+path)
		if f.addErr == nil && f.covered == "" {
			f.listed = true
		}
		return f.covered, f.addErr
	}
	d.vmStopped = func(config.Config, string) bool {
		f.checks++
		if f.startAtCheck != 0 && f.checks == f.startAtCheck {
			f.running = true
		}
		return f.vmUp && !f.running
	}
	d.shareApply = func(_ config.Config, _ []string, _ string, force bool, w io.Writer) int {
		if force {
			f.calls = append(f.calls, "apply -force")
		} else {
			f.calls = append(f.calls, "apply")
		}
		// The real guard (noLiveBoxes): without -force a VM that reads as not
		// running is refused, and so is any running box.
		if !force && (!f.running || f.boxesRunning) {
			io.WriteString(w, "refusing: the box VM reads as not running, or a box runs. Use -force.\n")
			return 1
		}
		io.WriteString(w, "stop… done (3 s)\nstart… done (20 s)\n")
		f.applied, f.copyApplied, f.running = f.listed, f.copyListed, true // ApplyMounts starts the VM, stopped or not
		return 0
	}
	d.shareState = func(_ config.Config, _ []string, _, path string) (string, error) {
		if path == copyPath {
			f.calls = append(f.calls, "copy-state")
			switch {
			case !f.vmUp:
				return "not_set_up", nil
			case !f.copyApplied:
				return "pending", nil
			}
			return "applied", nil
		}
		f.calls = append(f.calls, "state")
		switch {
		case f.stateErr != nil:
			return "", f.stateErr
		case !f.vmUp:
			return "not_set_up", nil
		case f.listed && !f.applied:
			return "pending", nil
		}
		return "applied", nil
	}
}

func boxStep(goos, in string, f *boxFake) (bool, string) {
	d := (&fakeInit{}).deps(goos)
	f.apply(&d)
	var out bytes.Buffer
	ok := initBoxStep(newTestUI(in, &out), config.Config{}, nil, "/data", "/w/proj", nil, d)
	return ok, out.String()
}

func calls(f *boxFake) string { return strings.Join(f.calls, ",") }

// #312: with no VM yet, the workspace goes into the folder list BEFORE box
// setup starts the VM, so the first boot has it and `box share list` shows
// nothing pending.
func TestBoxStepSharesBeforeSetupAndEndsApplied(t *testing.T) {
	f := &boxFake{}
	ok, out := boxStep("darwin", "", f)
	if !ok || calls(f) != "share /w/proj,copy /h/box-clones,setup,state" {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
	for _, w := range []string{"== step 1/8: box setup", "added /w/proj to the box VM's folders; box setup below starts the VM with it", "PASS image: fake", "its folder list is applied", "  done"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "Restart the box VM") || strings.Contains(out, "takes effect after") {
		t.Errorf("nothing is left to apply by hand:\n%s", out)
	}
	if strings.Index(out, "added /w/proj") > strings.Index(out, "PASS image: fake") {
		t.Errorf("the folder line must come before setup's output:\n%s", out)
	}
}

// The round-1 loop: a VM that is set up but stopped (a reboot, `box stop`) and
// a workspace new to the list. `box setup` cannot apply a changed list to a VM
// that is not running, so init adds the folder, asks, and applies it with
// -force (the VM is provably down, so nothing ends), which starts the VM with
// the list. Setup then runs against a running VM.
func TestBoxStepStoppedVMAddsThenAppliesThenSetsUp(t *testing.T) {
	f := &boxFake{vmUp: true, stopped: true}
	ok, out := boxStep("darwin", "\n", f)
	if !ok || calls(f) != "share /w/proj,state,copy /h/box-clones,apply -force,setup,state" {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
	for _, w := range []string{"Apply it now? [Y/n]", "start… done", "its folder list is applied", "  done"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "refusing") || strings.Contains(out, "stopped:") {
		t.Errorf("no refusal expected:\n%s", out)
	}
}

// The round-2 loop: the folder is already listed but was never applied (the
// user said no, or boxes ran), then the VM stopped, and init is run again. Setup
// first would hit its own "reads as not running" refusal on the pending list.
func TestBoxStepStoppedVMWithListedButUnappliedFolderApplies(t *testing.T) {
	f := &boxFake{vmUp: true, stopped: true, covered: "/w/proj", unapplied: true}
	ok, out := boxStep("darwin", "\n", f)
	if !ok || calls(f) != "share /w/proj,state,copy /h/box-clones,apply -force,setup,state" || !strings.Contains(out, "  done") || strings.Contains(out, "refusing") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// Declining on a stopped VM does not hand the user `apply -force` as the next
// step (by the time they run it the VM may run boxes): it says to run init, which
// checks the VM again, and names -force only for while the VM is still stopped.
func TestBoxStepStoppedVMDecliningNamesInit(t *testing.T) {
	f := &boxFake{vmUp: true, stopped: true}
	ok, out := boxStep("darwin", "n\n", f)
	if ok || calls(f) != "share /w/proj,state,copy /h/box-clones" || !strings.Contains(out, "run culibox init again") || !strings.Contains(out, "only safe while the VM is still stopped") || strings.Contains(out, "run `culibox box share apply -force`") || strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// The prompt can wait while `culibox serve` starts the VM for a boxed spawn. A
// forced apply would stop it (it skips the live-box guard), so init reads the VM
// again after the answer and uses the guarded apply when it is no longer
// stopped: the box that runs makes it refuse, and nothing is stopped.
func TestBoxStepVMStartedWhileAskingUsesTheGuardedApply(t *testing.T) {
	f := &boxFake{vmUp: true, stopped: true, boxesRunning: true, startAtCheck: 2}
	ok, out := boxStep("darwin", "\n", f)
	if ok || calls(f) != "share /w/proj,state,copy /h/box-clones,apply" || !strings.Contains(out, "has started since the check") || !strings.Contains(out, "refusing:") || !strings.Contains(out, "stopped:") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
	if strings.Contains(out, "apply -force") && strings.Contains(strings.Join(f.calls, ","), "apply -force") {
		t.Fatalf("a forced apply ran against a VM that started: %v", f.calls)
	}
}

// Started with no box in it: the guarded apply goes through, never forced.
func TestBoxStepVMStartedWhileAskingWithoutBoxesStillApplies(t *testing.T) {
	f := &boxFake{vmUp: true, stopped: true, startAtCheck: 2}
	ok, out := boxStep("darwin", "\n", f)
	if !ok || calls(f) != "share /w/proj,state,copy /h/box-clones,apply,setup,state" || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// Same VM, folder already applied: setup starts it and nothing is asked.
func TestBoxStepStoppedVMWithAppliedFolderAsksNothing(t *testing.T) {
	f := &boxFake{vmUp: true, stopped: true, covered: "/w"}
	ok, out := boxStep("darwin", "", f)
	if !ok || calls(f) != "share /w/proj,state,setup,state,copy-state" || strings.Contains(out, "Apply it now?") || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// A failed setup on an existing VM names a command that works from there: with
// boxes running, setup's own refusal says -force, and so does init's line.
func TestBoxStepSetupFailureOnAnExistingVMNamesForce(t *testing.T) {
	f := &boxFake{vmUp: true, boxesRunning: true, covered: "/w/proj", unapplied: true}
	ok, out := boxStep("darwin", "", f)
	if ok || calls(f) != "setup" || !strings.Contains(out, "refusing: 1 box(es) running") || !strings.Contains(out, "`culibox box setup -force`") || strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// A ready box whose user declines "Run box setup again?" and whose workspace is
// new: the folder is added, and init offers the restart instead of ending on
// "done" with the first boxed spawn refused.
func TestBoxStepReadyDeclinedNewFolderOffersApply(t *testing.T) {
	f := &boxFake{ready: true, vmUp: true}
	ok, out := boxStep("darwin", "\n\n", f)
	if !ok || calls(f) != "share /w/proj,state,copy /h/box-clones,apply,state" || !strings.Contains(out, "its folder list is applied") || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// Declining the restart is not "done": init stops with a command that works.
func TestBoxStepDecliningTheRestartStops(t *testing.T) {
	f := &boxFake{ready: true, vmUp: true}
	ok, out := boxStep("darwin", "\nn\n", f)
	if ok || calls(f) != "share /w/proj,state,copy /h/box-clones" || !strings.Contains(out, "stopped:") || !strings.Contains(out, "culibox box share apply") || strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// A box that runs makes apply refuse: init stops and names -force.
func TestBoxStepApplyRefusedWhileBoxesRun(t *testing.T) {
	f := &boxFake{ready: true, vmUp: true, boxesRunning: true}
	ok, out := boxStep("darwin", "\n\n", f)
	if ok || !strings.Contains(out, "refusing:") || !strings.Contains(out, "stopped:") || !strings.Contains(out, "box share apply -force") || strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// Re-running after a declined restart finds the folder listed (covered) and
// still pending: it offers the restart again rather than saying "done".
func TestBoxStepRerunWithListedButPendingFolderOffersApply(t *testing.T) {
	f := &boxFake{ready: true, vmUp: true, covered: "/w/proj"}
	d := (&fakeInit{}).deps("darwin")
	f.apply(&d)
	f.applied = false // listed, VM does not have it
	var out bytes.Buffer
	ok := initBoxStep(newTestUI("\n\n", &out), config.Config{}, nil, "/data", "/w/proj", nil, d)
	if !ok || calls(f) != "share /w/proj,state,copy /h/box-clones,apply,state" || !strings.Contains(out.String(), "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out.String())
	}
}

// Setup finishing with the workspace still pending is not "done": init stops
// and says how to finish.
func TestBoxStepFreshVMStopsWhenShareStaysPending(t *testing.T) {
	f := &boxFake{}
	d := (&fakeInit{}).deps("darwin")
	f.apply(&d)
	d.shareState = func(config.Config, []string, string, string) (string, error) { return "pending", nil }
	var out bytes.Buffer
	ok := initBoxStep(newTestUI("", &out), config.Config{}, nil, "/data", "/w/proj", nil, d)
	s := out.String()
	if ok || !strings.Contains(s, "stopped:") || !strings.Contains(s, "culibox box share apply") || strings.Contains(s, "  done") {
		t.Fatalf("ok=%v out=%s", ok, s)
	}
}

func TestBoxStepStopsWhenShareStateUnreadable(t *testing.T) {
	f := &boxFake{stateErr: errors.New("colima.yaml unreadable")}
	ok, out := boxStep("darwin", "", f)
	if ok || !strings.Contains(out, "stopped:") || !strings.Contains(out, "colima.yaml unreadable") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
}

// The workspace is applied when a read & write folder the VM mounts holds it: a
// whole-home VM mounts home, so a workspace under home counts, one outside it
// (an external volume) does not, and read-only never does.
func TestWorkspaceApplied(t *testing.T) {
	rw := func(p string) vmshares.Share { return vmshares.Share{Path: p, Mode: vmshares.RW} }
	ro := func(p string) vmshares.Share { return vmshares.Share{Path: p, Mode: vmshares.RO} }
	home := []vmshares.Share{rw("/Users/me")}
	for _, c := range []struct {
		name, ws string
		applied  []vmshares.Share
		want     bool
	}{
		{"under a whole-home mount", "/Users/me/work/proj", home, true},
		{"home itself", "/Users/me", home, true},
		{"case only (APFS)", "/users/ME/work", home, true},
		{"outside home", "/Volumes/x/proj", home, false},
		{"outside home, mounted rw", "/Volumes/x/proj", append([]vmshares.Share{rw("/Volumes/x")}, home...), true},
		{"outside home, mounted ro", "/Volumes/x/proj", []vmshares.Share{ro("/Volumes/x")}, false},
		{"whole home mounted ro", "/Users/me/proj", []vmshares.Share{ro("/Users/me")}, false},
		{"nothing mounted", "/Users/me/proj", nil, false},
		{"a sibling is not inside", "/Users/me2/proj", home, false},
	} {
		if got := workspaceApplied(c.ws, c.applied, true); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A case-only difference (APFS) or a symlinked spelling is the same folder, so
// init does not print a "sees ... through ..." line for it.
func TestSameFolder(t *testing.T) {
	if !sameFolder("/Users/Me/Work", "/users/me/work") || !sameFolder("/w/proj", "/w/proj") {
		t.Error("spellings of one folder must match")
	}
	if sameFolder("/w", "/w/proj") {
		t.Error("a parent is not the same folder")
	}
}

// Re-running on a machine whose list already covers the workspace adds
// nothing and prints no "added" line.
func TestBoxStepSetupWithShareAlreadyCovered(t *testing.T) {
	f := &boxFake{covered: "/w"}
	ok, out := boxStep("darwin", "", f)
	if !ok || calls(f) != "share /w/proj,copy /h/box-clones,setup,state" || !strings.Contains(out, "the box VM sees /w/proj through /w") || strings.Contains(out, "added /w/proj") || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

func TestBoxStepCoveredSpellingDifferingByCaseIsQuiet(t *testing.T) {
	f := &boxFake{covered: "/W/Proj"}
	_, out := boxStep("darwin", "", f)
	if strings.Contains(out, "sees") {
		t.Fatalf("a case-only difference is the same folder:\n%s", out)
	}
}

func TestBoxStepReadySkips(t *testing.T) {
	f := &boxFake{ready: true, vmUp: true, covered: "/w/proj"}
	ok, out := boxStep("darwin", "\n", f)
	if !ok || !strings.Contains(out, "Run box setup again? [y/N]") || !strings.Contains(out, "already done:") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	for _, c := range f.calls {
		if c == "setup" || c == "apply" {
			t.Fatalf("%s ran: %v", c, f.calls)
		}
	}
}

func TestBoxStepReadyYesRunsSetup(t *testing.T) {
	f := &boxFake{ready: true, vmUp: true, covered: "/w/proj"}
	ok, out := boxStep("darwin", "y\n", f)
	if !ok || calls(f) != "setup,share /w/proj,state,copy-state" || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

func TestBoxStepSetupFails(t *testing.T) {
	f := &boxFake{setupRC: 1}
	ok, out := boxStep("darwin", "", f)
	if ok || !strings.Contains(out, "stopped:") || !strings.Contains(out, "culibox box setup") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	if calls(f) != "share /w/proj,copy /h/box-clones,setup" {
		t.Fatalf("the folder state is not read after a failed setup: %v", f.calls)
	}
}

func TestBoxStepShareFails(t *testing.T) {
	f := &boxFake{addErr: errors.New("overlaps the data root")}
	ok, out := boxStep("darwin", "", f)
	if ok || !strings.Contains(out, "stopped:") || !strings.Contains(out, "culibox box share add") {
		t.Fatalf("ok=%v out=%s", ok, out)
	}
	if calls(f) != "share /w/proj" {
		t.Fatalf("the VM must not start without its folder: %v", f.calls)
	}
}

func TestBoxStepLinuxSetupOnly(t *testing.T) {
	f := &boxFake{}
	ok, out := boxStep("linux", "", f)
	if !ok || calls(f) != "setup" || !strings.Contains(out, "macOS") || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
	if f.copyDirs != 0 || strings.Contains(out, "box-clones") {
		t.Fatalf("Linux has no box VM: no copy folder is made or named (%d):\n%s", f.copyDirs, out)
	}
}

// #383: the folder the copy dialog suggests (<home>/box-clones) goes into the
// box VM's folders read & write in the same step as the workspace, and only
// where the VM starts or restarts with the list anyway: no VM yet (box setup
// boots with both), a stopped VM that lacks the workspace (the one forced apply
// starts it with both), a running VM that lacks it (the one apply). One start
// or restart each, never a second one.
const copyAdded = "added /h/box-clones to the box VM's folders for private copies of git repos"

func TestBoxStepCopyFolderJoinsTheWorkspaceInOneStartOrRestart(t *testing.T) {
	for _, c := range []struct {
		name, in, calls, line string
		f                     *boxFake
	}{
		{"no VM yet: box setup boots with both", "", "share /w/proj,copy /h/box-clones,setup,state",
			copyAdded + "; box setup below starts the VM with it", &boxFake{}},
		{"stopped VM without the workspace: the one forced apply", "\n", "share /w/proj,state,copy /h/box-clones,apply -force,setup,state",
			copyAdded, &boxFake{vmUp: true, stopped: true}},
		{"running VM without the workspace: the one apply", "\n\n", "share /w/proj,state,copy /h/box-clones,apply,state",
			copyAdded, &boxFake{ready: true, vmUp: true}},
		{"running VM, setup again, without the workspace", "y\n\n", "setup,share /w/proj,state,copy /h/box-clones,apply,state",
			copyAdded, &boxFake{ready: true, vmUp: true}},
	} {
		ok, out := boxStep("darwin", c.in, c.f)
		if !ok || calls(c.f) != c.calls || !strings.Contains(out, c.line+"\n") || !strings.Contains(out, "  done") {
			t.Errorf("%s: ok=%v calls=%v out=%s", c.name, ok, c.f.calls, out)
		}
		if !c.f.copyListed || !c.f.copyApplied || c.f.copyDirs == 0 {
			t.Errorf("%s: the VM must end with the copy folder (listed %v applied %v, made %d)", c.name, c.f.copyListed, c.f.copyApplied, c.f.copyDirs)
		}
		if strings.Contains(out, "culibox box share add /h/box-clones") {
			t.Errorf("%s: nothing is left to do by hand:\n%s", c.name, out)
		}
	}
}

// A re-run on a VM that already has the workspace restarts nothing for the copy
// folder: today's step does not restart that VM, so neither does this. It
// changes nothing either (a pending entry would make the next box setup restart
// the VM by itself) and names the commands that add it.
func TestBoxStepRerunWithTheWorkspaceAppliedNeverRestartsForTheCopyFolder(t *testing.T) {
	const hint = "private copies of git repos go in /h/box-clones by default, and the box VM does not have it yet; to add it, run `culibox box share add /h/box-clones`, then `culibox box share apply` (restarts the box VM)"
	for _, c := range []struct {
		name, in, calls string
		f               *boxFake
	}{
		{"ready, setup declined", "\n", "share /w/proj,state,copy-state", &boxFake{ready: true, vmUp: true, covered: "/w/proj"}},
		{"ready, setup again", "y\n", "setup,share /w/proj,state,copy-state", &boxFake{ready: true, vmUp: true, covered: "/w/proj"}},
		{"stopped, workspace applied", "", "share /w/proj,state,setup,state,copy-state", &boxFake{vmUp: true, stopped: true, covered: "/w"}},
	} {
		ok, out := boxStep("darwin", c.in, c.f)
		if !ok || calls(c.f) != c.calls || !strings.Contains(out, hint+"\n") || strings.Contains(out, "Apply it now?") {
			t.Errorf("%s: ok=%v calls=%v out=%s", c.name, ok, c.f.calls, out)
		}
		if c.f.copyListed {
			t.Errorf("%s: the list must not change on a VM this step does not restart", c.name)
		}
	}
	// Once the VM has it, a re-run says nothing about it.
	f := &boxFake{ready: true, vmUp: true, covered: "/w/proj", copyHad: true}
	ok, out := boxStep("darwin", "\n", f)
	if !ok || calls(f) != "share /w/proj,state,copy-state" || strings.Contains(out, "box-clones") || !strings.Contains(out, "already done:") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// A copy folder that cannot be added is said, with the reason, and init goes on:
// the workspace is what boxes need, and the copy dialog names the fix.
func TestBoxStepCopyFolderFailureIsSaidAndInitGoesOn(t *testing.T) {
	f := &boxFake{copyErr: errors.New("~/box-clones holds ~/box-clones/orig, which the box VM may only read")}
	ok, out := boxStep("darwin", "", f)
	want := "/h/box-clones, where private copies of git repos go by default, was not added to the box VM's folders: ~/box-clones holds ~/box-clones/orig, which the box VM may only read"
	if !ok || calls(f) != "share /w/proj,copy /h/box-clones,setup,state" || !strings.Contains(out, want+"\n") || !strings.Contains(out, "  done") {
		t.Fatalf("ok=%v calls=%v out=%s", ok, f.calls, out)
	}
}

// The real copy folder: <home>/box-clones, made 0700 when missing; one that
// exists keeps its mode.
func TestInitCopyParentDirMakesIt0700(t *testing.T) {
	home := t.TempDir()
	dir, err := initCopyParentDir(home)
	if err != nil || dir != filepath.Join(home, "box-clones") {
		t.Fatalf("%q %v", dir, err)
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("made %v %v, want a 0700 folder", fi, err)
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := initCopyParentDir(home); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o750 {
		t.Fatalf("an existing folder's mode changed to %v", fi.Mode().Perm())
	}
}

func finishStep(t *testing.T, cfg config.Config, rc int, failed ...doctor.Result) (int, string) {
	return finishStepSelf(t, "", cfg, rc, failed...)
}

// finishStepSelf is finishStep with d.self returning self ("" is the default
// fake, which is "culibox"); u.cmd is set as runInit sets it.
func finishStepSelf(t *testing.T, self string, cfg config.Config, rc int, failed ...doctor.Result) (int, string) {
	t.Helper()
	return finishStepWith(t, &fakeInit{}, "linux", "", self, cfg, rc, failed...)
}

// finishStepWith runs step 8 on f's fake machine with in typed at the
// questions; self is as in finishStepSelf.
func finishStepWith(t *testing.T, f *fakeInit, goos, in, self string, cfg config.Config, rc int, failed ...doctor.Result) (int, string) {
	t.Helper()
	d := f.deps(goos)
	if self != "" {
		d.self = func() string { return self }
	}
	d.doctor = func(_ config.Config, _ config.Source, _ []string, w io.Writer) (int, []doctor.Result) {
		io.WriteString(w, "PASS config: fake\n")
		return rc, failed
	}
	var out bytes.Buffer
	u := newTestUI(in, &out)
	u.cmd = initCmdName(d)
	code := initFinishStep(u, cfg, config.Source{}, nil, t.TempDir(), d)
	return code, out.String()
}

const (
	svcQuestion    = "Run CuliBox as a service, so it starts when you log in and keeps running? [y/N]"
	svcInstalledLn = "CuliBox runs as a service now (culibox service status shows it)."
)

func lingerQuestion(user string) string {
	return "Turn on linger for " + user + " now (runs loginctl enable-linger " + user + "; it may ask for your password)? [y/N]"
}

var svcCfg = config.Config{BindAddr: "127.0.0.1:8899"}

func TestInitServiceOfferDeclined(t *testing.T) {
	f := &fakeInit{}
	code, out := finishStepWith(t, f, "linux", "n\n", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 0 {
		t.Fatalf("exit %d, installs %d: %s", code, len(f.installs), out)
	}
	for _, w := range []string{svcQuestion, "Start CuliBox: culibox serve", "Then open: http://127.0.0.1:8899/login#token="} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, svcInstalledLn) {
		t.Errorf("declined, yet it says the service runs:\n%s", out)
	}
	if strings.Index(out, svcQuestion) > strings.Index(out, "Start CuliBox:") {
		t.Errorf("the question comes before the Start line:\n%s", out)
	}
}

func TestInitServiceOfferEOF(t *testing.T) {
	f := &fakeInit{}
	code, out := finishStepWith(t, f, "linux", "", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 0 || len(f.enabled) != 0 {
		t.Fatalf("exit %d, installs %d: %s", code, len(f.installs), out)
	}
	if !strings.Contains(out, svcQuestion) || !strings.Contains(out, "Start CuliBox: culibox serve") {
		t.Errorf("end of input is not \"declined\":\n%s", out)
	}
}

func TestInitServiceInstalled(t *testing.T) {
	f := &fakeInit{installOut: "installed /u/culibox.service and started it\n"}
	code, out := finishStepWith(t, f, "linux", "y\n", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 1 {
		t.Fatalf("exit %d, installs %d: %s", code, len(f.installs), out)
	}
	if got := f.installs[0].cfg.BindAddr; got != "127.0.0.1:8899" {
		t.Errorf("install got another cfg: %+v", f.installs[0].cfg)
	}
	if f.installs[0].dataDir == "" {
		t.Errorf("install was not told init's data dir")
	}
	for _, w := range []string{svcQuestion, "installed /u/culibox.service and started it", svcInstalledLn, "Then open: http://127.0.0.1:8899/login#token="} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "Start CuliBox:") {
		t.Errorf("the service runs, yet it says to start CuliBox:\n%s", out)
	}
}

func TestInitLingerOffered(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
	}{{"y\ny\n", 1}, {"y\nn\n", 0}} {
		f := &fakeInit{lingerKnown: true, lingerUser: "sam"}
		code, out := finishStepWith(t, f, "linux", tc.in, "", svcCfg, 0)
		if code != 0 || len(f.enabled) != tc.want {
			t.Fatalf("%q: exit %d, enableLinger calls %v: %s", tc.in, code, f.enabled, out)
		}
		if tc.want == 1 && f.enabled[0] != "sam" {
			t.Errorf("linger turned on for %q", f.enabled[0])
		}
		const on = "linger: on (the service keeps running after you log out and starts at boot)"
		if got := strings.Contains(out, on); got != (tc.want == 1) {
			t.Errorf("%q: linger-on line printed = %v:\n%s", tc.in, got, out)
		}
		if !strings.Contains(out, lingerQuestion("sam")) || !strings.Contains(out, svcInstalledLn) {
			t.Errorf("%q: output lacks the linger question or the service line:\n%s", tc.in, out)
		}
		if strings.Index(out, svcQuestion) > strings.Index(out, lingerQuestion("sam")) {
			t.Errorf("the linger question comes first:\n%s", out)
		}
	}
}

func TestInitLingerFails(t *testing.T) {
	f := &fakeInit{lingerKnown: true, lingerUser: "sam", enableErr: errors.New("exit status 1")}
	code, out := finishStepWith(t, f, "linux", "y\ny\n", "", svcCfg, 0)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if want := "could not turn on linger (exit status 1); run it yourself: loginctl enable-linger sam"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if strings.Contains(out, "linger: on") {
		t.Errorf("a failed linger says it is on:\n%s", out)
	}
}

func TestInitLingerNotAskedWhenUnknownOrOn(t *testing.T) {
	// macOS: linger is not a thing there (known=false).
	f := &fakeInit{}
	code, out := finishStepWith(t, f, "darwin", "y\n", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 1 || strings.Contains(out, "linger") {
		t.Errorf("unknown linger: exit %d, installs %d:\n%s", code, len(f.installs), out)
	}
	// Already on: nothing to turn on.
	f = &fakeInit{lingerKnown: true, lingerOn: true}
	code, out = finishStepWith(t, f, "linux", "y\n", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 1 || strings.Contains(out, "Turn on linger") || len(f.enabled) != 0 {
		t.Errorf("linger on: exit %d, installs %d:\n%s", code, len(f.installs), out)
	}
}

// Review focus 5: init over ssh on macOS, or beside a hand-run serve.
func TestInitServiceInstallRefusedFallsBack(t *testing.T) {
	f := &fakeInit{installRC: 1, installOut: "culibox service install: a CuliBox is already serving /d; stop it\n", lingerKnown: true}
	code, out := finishStepWith(t, f, "linux", "y\n", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 1 {
		t.Fatalf("exit %d, installs %d: %s", code, len(f.installs), out)
	}
	for _, w := range []string{"a CuliBox is already serving /d; stop it", "Start CuliBox: culibox serve", "Then open: http://127.0.0.1:8899/login#token="} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, svcInstalledLn) || strings.Contains(out, "Turn on linger") || len(f.enabled) != 0 {
		t.Errorf("a refused install is not a service:\n%s", out)
	}
}

func TestInitServiceAlreadyInstalled(t *testing.T) {
	f := &fakeInit{svcInstalled: true, lingerKnown: true}
	code, out := finishStepWith(t, f, "linux", "y\n", "", svcCfg, 0)
	if code != 0 || len(f.installs) != 0 || strings.Contains(out, svcQuestion) {
		t.Fatalf("exit %d, installs %d:\n%s", code, len(f.installs), out)
	}
	if len(f.enabled) != 1 || !strings.Contains(out, lingerQuestion("alex")) {
		t.Errorf("linger is still offered when off:\n%s", out)
	}
	const want = "CuliBox is set up as a service (culibox service status shows whether it is running)."
	if strings.Contains(out, "Start CuliBox:") || strings.Contains(out, svcInstalledLn) || !strings.Contains(out, want) {
		t.Errorf("an installed service says %q, not \"runs now\" or the Start line:\n%s", want, out)
	}
}

func TestInitServiceNotOfferedOnFail(t *testing.T) {
	f := &fakeInit{lingerKnown: true}
	code, out := finishStepWith(t, f, "linux", "y\ny\n", "", svcCfg, 1,
		doctor.Result{Status: doctor.Fail, Check: "box image", Detail: "missing"})
	if code != 1 || !strings.Contains(out, "stopped:") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if strings.Contains(out, svcQuestion) || strings.Contains(out, "linger") || len(f.installs) != 0 || len(f.enabled) != 0 {
		t.Errorf("a failing init offered the service:\n%s", out)
	}
	// A login that cannot be prepared stops too.
	t.Setenv("CB_INIT_TEST_NOPW", "")
	f = &fakeInit{}
	code, out = finishStepWith(t, f, "linux", "y\n", "", config.Config{BindAddr: "127.0.0.1:8899", PasswordEnv: "CB_INIT_TEST_NOPW"}, 0)
	if code != 1 || strings.Contains(out, svcQuestion) || len(f.installs) != 0 {
		t.Errorf("exit %d, no login, yet:\n%s", code, out)
	}
}

func TestInitServiceOfferedWithCredentialRowsOnly(t *testing.T) {
	f := &fakeInit{}
	code, out := finishStepWith(t, f, "linux", "y\n", "", svcCfg, 1,
		doctor.Result{Status: doctor.Fail, Check: "aws-connection gone", Detail: "x"})
	if code != 0 || len(f.installs) != 1 || !strings.Contains(out, "needs attention") {
		t.Errorf("exit %d, installs %d:\n%s", code, len(f.installs), out)
	}
}

func TestInitForwardLine(t *testing.T) {
	for bind, want := range map[string]string{
		"127.0.0.1:8899":  "`ssh -L 8899:127.0.0.1:8899 <this host>`",
		"localhost:9000":  "`ssh -L 9000:localhost:9000 <this host>`",
		"[::1]:8899":      "`ssh -L 8899:[::1]:8899 <this host>`",
		"0.0.0.0:8899":    "",
		"192.0.2.10:8899": "",
	} {
		got := initForwardLine(bind)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", bind, got)
		}
		if got != "" && !strings.Contains(got, "docs/REMOTE-ACCESS.md") {
			t.Errorf("%s: no pointer to the remote-access doc: %q", bind, got)
		}
	}
}

func TestFinishPrintsLoginURL(t *testing.T) {
	code, out := finishStep(t, config.Config{BindAddr: "127.0.0.1:8899"}, 0)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, w := range []string{"PASS config: fake", "Start CuliBox: culibox serve", "Then open: http://127.0.0.1:8899/login#token=", "  done"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	open, fwd := strings.Index(out, "Then open:"), strings.Index(out, "On another machine? Forward the port: `ssh -L 8899:127.0.0.1:8899 <this host>`")
	if open < 0 || fwd < open {
		t.Errorf("the forward line must follow Then open:\n%s", out)
	}

	// A culibox that the shell would not run is named by its path.
	self := filepath.Join(t.TempDir(), "culibox")
	_, out = finishStepSelf(t, self, config.Config{BindAddr: "127.0.0.1:8899"}, 0)
	if !strings.Contains(out, "Start CuliBox: "+self+" serve") {
		t.Errorf("the binary is not named by its path:\n%s", out)
	}

	t.Setenv("CB_INIT_TEST_PW", "a-long-enough-password")
	code, out = finishStep(t, config.Config{BindAddr: "127.0.0.1:8899", PasswordEnv: "CB_INIT_TEST_PW"}, 0)
	if code != 0 || !strings.Contains(out, "password") || strings.Contains(out, "#token=") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !strings.Contains(out, "`ssh -L 8899:127.0.0.1:8899 <this host>`") {
		t.Fatalf("password mode lacks the forward line: %s", out)
	}
	if strings.Contains(out, "a-long-enough-password") {
		t.Fatalf("the password was printed: %s", out)
	}
}

func TestFinishDoctorFailExits1(t *testing.T) {
	cfg := config.Config{BindAddr: "127.0.0.1:8899"}
	code, out := finishStep(t, cfg, 1)
	if code != 1 || !strings.Contains(out, "stopped:") || !strings.Contains(out, "culibox serve") {
		t.Fatalf("exit %d: %s", code, out)
	}
	// One credential row does not excuse another kind of FAIL beside it.
	code, out = finishStep(t, cfg, 1,
		doctor.Result{Status: doctor.Fail, Check: "box image", Detail: "missing"},
		doctor.Result{Status: doctor.Fail, Check: "aws-connection gone", Detail: "source_profile gone missing"})
	if code != 1 || !strings.Contains(out, "stopped:") || strings.Contains(out, "needs attention") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// DC13: the doctor-failure stop is also the closing instruction, so it names
// this binary by its path when the shell would not find it.
func TestFinishDoctorFailStopNamesTheBinaryByPath(t *testing.T) {
	self := filepath.Join(t.TempDir(), "culibox")
	code, out := finishStepSelf(t, self, config.Config{BindAddr: "127.0.0.1:8899"}, 1)
	if code != 1 || !strings.Contains(out, "check with `"+self+" doctor`, then start CuliBox with "+self+" serve") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if strings.Contains(out, "`culibox doctor`") || strings.Contains(out, " culibox serve") {
		t.Fatalf("a bare culibox in the stop line: %s", out)
	}
}

// #366: a broken AWS connection is not a broken CuliBox. Step 8 still prints
// the login URL, lists the connection with its fix, and finishes.
func TestFinishCredentialOnlyFailFinishes(t *testing.T) {
	code, out := finishStep(t, config.Config{BindAddr: "127.0.0.1:8899"}, 1, doctor.Result{
		Status: doctor.Fail, Check: "aws-connection gone",
		Detail: "source_profile gone missing; fix: create it with `aws configure sso --profile gone`"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, w := range []string{"Then open: http://127.0.0.1:8899/login#token=",
		"needs attention (CuliBox is ready; these credentials are not):",
		"  aws-connection gone: source_profile gone missing", "aws configure sso --profile gone", "  done"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "stopped:") {
		t.Errorf("a credential-only FAIL must not stop init:\n%s", out)
	}
	if strings.Index(out, "Then open:") > strings.Index(out, "needs attention") {
		t.Errorf("the login URL comes before the credentials list:\n%s", out)
	}
}

func TestFinishReadOnlyGateFailFinishes(t *testing.T) {
	code, out := finishStep(t, config.Config{BindAddr: "127.0.0.1:8899"}, 1,
		doctor.Result{Status: doctor.Fail, Check: "aws-connection x read-only gate", Detail: "write role is not gated"},
		doctor.Result{Status: doctor.Fail, Check: "aws-binding y", Detail: "cannot assume"})
	if code != 0 || !strings.Contains(out, "needs attention") || strings.Contains(out, "stopped:") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// A login that cannot be prepared sets the exit code too; with no failed row
// that must never read as "only credentials failed".
func TestFinishLoginFailureStillStops(t *testing.T) {
	t.Setenv("CB_INIT_TEST_NOPW", "")
	code, out := finishStep(t, config.Config{BindAddr: "127.0.0.1:8899", PasswordEnv: "CB_INIT_TEST_NOPW"}, 0)
	if code != 1 || !strings.Contains(out, "the login cannot be prepared") || !strings.Contains(out, "stopped:") ||
		strings.Contains(out, "needs attention") || strings.Contains(out, "  done") {
		t.Fatalf("exit %d: %s", code, out)
	}
	// Even with a credential row listed: the login is what failed.
	code, out = finishStep(t, config.Config{BindAddr: "127.0.0.1:8899", PasswordEnv: "CB_INIT_TEST_NOPW"}, 1,
		doctor.Result{Status: doctor.Fail, Check: "aws-connection gone", Detail: "x"})
	if code != 1 || !strings.Contains(out, "stopped:") || strings.Contains(out, "  done") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestCredentialRow(t *testing.T) {
	for check, want := range map[string]bool{
		"aws-connection prod": true, "aws-connection prod base role": true, "aws-binding dev": true,
		"aws-binding dev read-only gate": true, "aws-binding": false, "aws-connections x": false,
		"box image": false, "": false,
	} {
		if got := credentialRow(check); got != want {
			t.Errorf("credentialRow(%q) = %v, want %v", check, got, want)
		}
	}
}

func TestInitBoxSetupFailureExits1(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	d := f.deps("linux")
	d.boxSetup = func(config.Config, []string, io.Writer) int { return 1 }
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, d); code != 1 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "culibox box setup") || strings.Contains(out.String(), "step 8/8") {
		t.Fatalf("out=%s", out.String())
	}
}

func TestInitWritesConfigThenUsesIt(t *testing.T) {
	home := initHome(t)
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	d := f.deps("linux")
	var setupCwd, doctorCwd string
	d.boxSetup = func(c config.Config, _ []string, _ io.Writer) int { setupCwd = c.DefaultCwd; return 0 }
	d.doctor = func(c config.Config, _ config.Source, _ []string, _ io.Writer) (int, []doctor.Result) {
		doctorCwd = c.DefaultCwd
		return 0, nil
	}
	var out bytes.Buffer
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest), true, &out, d); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	ws := filepath.Join(home, "work")
	if setupCwd != ws || doctorCwd != ws {
		t.Fatalf("box setup and doctor must see the written config: %q %q", setupCwd, doctorCwd)
	}
	target := filepath.Join(home, ".local", "share", "culibox", "config.json")
	c, err := config.Load(target)
	if err != nil || c.DefaultCwd != ws || c.DefaultRuntime != config.RuntimeBox {
		t.Fatalf("config %+v %v", c, err)
	}
	for _, w := range []string{"== step 5/8: config", "== step 6/8: Claude token", "== step 7/8: box setup", "== step 8/8: doctor and login URL"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("output lacks %q:\n%s", w, out.String())
		}
	}
}

// snapshot is every regular file under dir with its bytes.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		m[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestInitRerunConfiguredMachine(t *testing.T) {
	home := initHome(t)
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	ws := filepath.Join(home, "work")
	for _, dir := range []string{dataDir, ws} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The config exactly as init writes it.
	plan, _, err := config.PlanInitWrite(nil, config.InitEdit{DefaultCwd: ws, VMCPUs: 4, VMMemoryGiB: 8, Account: initAccountName})
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteFileAtomic(filepath.Join(dataDir, "config.json"), plan); err != nil {
		t.Fatal(err)
	}
	// The token in the store and the account pointing at it.
	k := secretstore.NewFakeKeeper(false)
	st := secretstore.Open(dataDir, k, nil)
	if err := st.Init(nil, "t"); err != nil {
		t.Fatal(err)
	}
	if err := st.Set(account.TokenID(initAccountName), []byte(tokTest), "t"); err != nil {
		t.Fatal(err)
	}
	as, err := account.Open(filepath.Join(dataDir, "accounts.json"), dataDir, filepath.Join(home, "claude-default"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.Create(account.Account{Name: initAccountName, Provider: account.ProviderClaude, TokenSecret: account.TokenID(initAccountName)}); err != nil {
		t.Fatal(err)
	}
	as.Close()
	// A serve already ran: the login token exists.
	if _, err := auth.ResolveLogin(config.Config{}, dataDir); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dataDir)

	f := &fakeInit{have: allHave("abduco", "docker", "colima", "claude")}
	d := f.deps("darwin")
	d.newKeeper = func(string) secretstore.Keeper { return k }
	d.readSecret = func() ([]byte, error) { t.Fatal("a configured machine must read no secret"); return nil, nil }
	d.vmSetUp = func(config.Config, string) bool { return true }
	bf := &boxFake{ready: true, vmUp: true, covered: ws}
	bf.apply(&d)
	doctorRan := false
	d.doctor = func(_ config.Config, _ config.Source, _ []string, w io.Writer) (int, []doctor.Result) {
		doctorRan = true
		io.WriteString(w, "PASS boxed claude token: fake\n")
		return 0, nil
	}
	var out bytes.Buffer
	code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader("\n\n\n"), true, &out, d)
	s := out.String()
	if code != 0 {
		t.Fatalf("exit %d: %s", code, s)
	}
	noToken(t, s)
	if n := strings.Count(s, "already done: "); n != 7 {
		t.Errorf("want 7 already-done lines, got %d:\n%s", n, s)
	}
	if strings.Count(s, "\n  done\n") != 1 || !strings.HasSuffix(s, "  done\n") {
		t.Errorf("only step 8 ends in done, last:\n%s", s)
	}
	for _, bad := range []string{"skipped:", "stopped:", "Write ", "Apply?"} {
		if strings.Contains(s, bad) {
			t.Errorf("output has %q:\n%s", bad, s)
		}
	}
	if !doctorRan || !strings.Contains(s, "PASS boxed claude token: fake") || !strings.Contains(s, "/login#token=") {
		t.Errorf("step 8 must run doctor and print the URL:\n%s", s)
	}
	if _, err := os.Lstat(filepath.Join(home, "culibox")); err == nil {
		t.Error("an existing config must not get a Desk from init")
	}
	for _, c := range bf.calls {
		if strings.Contains(c, "culibox") {
			t.Errorf("no Desk share on an existing config: %v", bf.calls)
		}
		if c == "setup" || len(f.runs) != 0 {
			t.Fatalf("nothing may run: calls=%v runs=%v", bf.calls, f.runs)
		}
	}
	after := snapshot(t, dataDir)
	if len(after) != len(before) {
		t.Errorf("files appeared or vanished: before %d, after %d", len(before), len(after))
	}
	for p, b := range before {
		if after[p] != b {
			t.Errorf("%s changed", p)
		}
	}
}

func TestRealInitDepsNeverReachABoxWithoutDocker(t *testing.T) {
	d := realInitDeps(t.TempDir(), "", false, false)
	cfg := config.Config{DockerBin: "culibox-no-such-docker", ColimaBin: "culibox-no-such-colima"}
	if d.vmSetUp(cfg, t.TempDir()) {
		t.Fatal("no colima: the VM is not set up")
	}
	if d.boxReady(cfg, nil, t.TempDir()) {
		t.Fatal("no docker: the box is not ready")
	}
}

var (
	tierPass   = doctor.Result{Status: doctor.Pass, Check: "boxed tier", Detail: "docker found"}
	imagePass  = doctor.Result{Status: doctor.Pass, Check: "box image", Detail: "current"}
	tokenPass  = doctor.Result{Status: doctor.Pass, Check: "boxed claude token", Detail: "1 agent"}
	tokenLock  = doctor.Result{Status: doctor.Warn, Check: "boxed claude token", Detail: "locked"}
	stoppedBox = doctor.Result{Status: doctor.Warn, Check: "stopped boxes", Detail: "x"}
)

func TestInitBoxReadyFrom(t *testing.T) {
	yes := func() bool { return true }
	no := func() bool { return false }
	cases := []struct {
		name         string
		goos         string
		rep          doctor.BoxTierReport
		stored, imgs func() bool
		want         bool
	}{
		{"linux all pass", "linux", doctor.BoxTierReport{Rows: []doctor.Result{tierPass}, Token: tokenPass}, no, yes, true},
		{"linux image missing", "linux", doctor.BoxTierReport{Rows: []doctor.Result{tierPass}, Token: tokenPass}, no, no, false},
		{"linux locked, token stored", "linux", doctor.BoxTierReport{Rows: []doctor.Result{tierPass}, Token: tokenLock, TokenLockedOnly: true}, yes, yes, true},
		{"linux locked, token not stored", "linux", doctor.BoxTierReport{Rows: []doctor.Result{tierPass}, Token: tokenLock, TokenLockedOnly: true}, no, yes, false},
		{"linux token WARN not only locked", "linux", doctor.BoxTierReport{Rows: []doctor.Result{tierPass}, Token: tokenLock}, yes, yes, false},
		{"linux another WARN", "linux", doctor.BoxTierReport{Rows: []doctor.Result{tierPass, stoppedBox}, Token: tokenPass}, yes, yes, false},
		{"darwin all pass", "darwin", doctor.BoxTierReport{Rows: []doctor.Result{tierPass, imagePass, tokenPass}, Token: tokenPass}, no, no, true},
		{"darwin no image row (VM stopped)", "darwin", doctor.BoxTierReport{Rows: []doctor.Result{tierPass, tokenPass}, Token: tokenPass}, no, yes, false},
		{"darwin locked, token stored", "darwin", doctor.BoxTierReport{Rows: []doctor.Result{tierPass, imagePass, tokenLock}, Token: tokenLock, TokenLockedOnly: true}, yes, no, true},
		{"darwin locked, token not stored", "darwin", doctor.BoxTierReport{Rows: []doctor.Result{tierPass, imagePass, tokenLock}, Token: tokenLock, TokenLockedOnly: true}, no, no, false},
	}
	for _, c := range cases {
		if got := initBoxReadyFrom(c.goos, c.rep, c.stored, c.imgs); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// On Linux the store is a passphrase store whose CLI unlock expires: a locked
// store holding the box token is still a ready box, so a re-run asks before
// running box setup again. The token is default's, or claude-box's.
func TestBoxStepLinuxLockedStoreWithTokenIsReady(t *testing.T) {
	for _, id := range []string{tokDefID, tokAcctID} {
		t.Run(id, func(t *testing.T) {
			f := newTokFix(t, true)
			if id == tokAcctID {
				f.seed(tokPass)
			} else {
				f.saveDefaultToken(tokPass)
			}
			if !f.store().Status().Locked {
				t.Fatal("setup: the store must be locked")
			}
			rep := doctor.BoxTierReport{Rows: []doctor.Result{tierPass}, Token: tokenLock, TokenLockedOnly: true}
			d := (&fakeInit{}).deps("linux")
			d.boxReady = func(config.Config, []string, string) bool {
				return initBoxReadyFrom("linux", rep, func() bool { return initTokenStored(f.dataDir, f.k) }, func() bool { return true })
			}
			setupRan := false
			d.boxSetup = func(config.Config, []string, io.Writer) int { setupRan = true; return 0 }
			var out bytes.Buffer
			ok := initBoxStep(newTestUI("\n", &out), config.Config{}, nil, f.dataDir, "/w/proj", nil, d)
			s := out.String()
			if !ok || setupRan || !strings.Contains(s, "Run box setup again? [y/N]") || !strings.Contains(s, "already done:") {
				t.Fatalf("ok=%v setupRan=%v out=%s", ok, setupRan, s)
			}
			noToken(t, s)
		})
	}
}

// saveDefaultToken makes a locked store holding default's token, with the
// pointer and no account.
func (f *tokFix) saveDefaultToken(pass string) {
	f.t.Helper()
	if err := f.store().Init([]byte(pass), "t"); err != nil {
		f.t.Fatal(err)
	}
	if err := f.store().Set(tokDefID, []byte(tokTest), "t"); err != nil {
		f.t.Fatal(err)
	}
	as, err := account.Open(f.accountsPath(), f.dataDir, filepath.Join(f.dataDir, "..", "claude-default"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer as.Close()
	if _, err := as.SetDefaultToken(tokDefID); err != nil {
		f.t.Fatal(err)
	}
}

func TestInitTokenStoredNeedsTheTokenID(t *testing.T) {
	f := newTokFix(t, true)
	if initTokenStored(f.dataDir, f.k) {
		t.Fatal("no store: not stored")
	}
	if err := f.store().Init([]byte(tokPass), "t"); err != nil {
		t.Fatal(err)
	}
	if err := f.store().Set("OTHER_SECRET", []byte("x"), "t"); err != nil {
		t.Fatal(err)
	}
	// A value no account points at is no token a box can use.
	for _, id := range []string{tokDefID, tokAcctID} {
		if err := f.store().Set(id, []byte(tokTest), "t"); err != nil {
			t.Fatal(err)
		}
	}
	if initTokenStored(f.dataDir, f.k) {
		t.Fatal("nothing points at a stored token")
	}
	// A codex account of that name holds no Claude token.
	f.createAccount(account.Account{Name: "claude-box", Provider: account.ProviderCodex, TokenSecret: tokAcctID})
	if initTokenStored(f.dataDir, f.k) {
		t.Fatal("a codex account's token is not a Claude token")
	}
}

// vmIsStopped is true only for a status that says "stopped". A status that is
// neither running nor stopped (colima says "not running" but the docker socket
// still answers) and a failed read both leave a box possibly running.
func TestVMIsStopped(t *testing.T) {
	status := func(st boxvm.Status, err error) func(context.Context) (boxvm.Status, error) {
		return func(context.Context) (boxvm.Status, error) { return st, err }
	}
	for _, c := range []struct {
		name string
		st   boxvm.Status
		err  error
		want bool
	}{
		{"stopped", boxvm.Status{Stopped: true}, nil, true},
		{"running", boxvm.Status{Running: true}, nil, false},
		{"neither: a box may still run", boxvm.Status{}, nil, false},
		{"read failed", boxvm.Status{Stopped: true}, errors.New("colima status: unreadable output"), false},
	} {
		if got := vmIsStopped(context.Background(), status(c.st, c.err)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWorkspaceShareState(t *testing.T) {
	home := []vmshares.Share{{Path: "/Users/me", Mode: vmshares.RW}}
	for _, c := range []struct {
		name    string
		setUp   bool
		ws      string
		applied []vmshares.Share
		want    string
	}{
		{"not set up, even if the list would cover it", false, "/Users/me/proj", home, "not_set_up"},
		{"not set up, nothing applied", false, "/Users/me/proj", nil, "not_set_up"},
		{"set up and held", true, "/Users/me/proj", home, "applied"},
		{"set up and not held", true, "/Volumes/x/proj", home, "pending"},
	} {
		if got := workspaceShareState(c.setUp, c.ws, c.applied, true); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// An explicit -config given to culibox init is the config the installed unit
// runs: init hands its path to the service-install seam (the real one puts it in
// the unit's -config argument), and the default file's path is never added.
func TestInitExplicitConfigReachesServiceInstall(t *testing.T) {
	home := initHome(t)
	cfgPath := filepath.Join(home, "elsewhere", "my.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"bind_addr":"127.0.0.1:8899"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeInit{have: allHave("abduco", "docker", "claude")}
	var out bytes.Buffer
	a := cliArgs{Cmd: "init", ConfigPath: cfgPath, ConfigSet: true}
	if code := runInit(a, home, strings.NewReader(wsAnswer+"y\nn\ny\n"), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if len(f.installs) != 1 || f.installs[0].src.Path != cfgPath {
		t.Fatalf("installs = %+v, want one call whose src.Path is %q:\n%s", f.installs, cfgPath, out.String())
	}
	// The real seam turns that into the unit's -config argument.
	if got := serviceInstallArgs(f.installs[0].src, true); !got.ConfigSet || got.ConfigPath != cfgPath || got.Cmd != "service" || got.Sub != "install" {
		t.Fatalf("explicit: %+v", got)
	}
	// Without -config the unit reads the default files, so no -config argument.
	if got := serviceInstallArgs(config.Source{Path: "/h/.config/culibox/config.json"}, false); got.ConfigSet || got.ConfigPath != "" {
		t.Fatalf("default config: %+v, want no -config", got)
	}
	// And that run of init puts none in the seam's source either.
	home = initHome(t)
	f = &fakeInit{have: allHave("abduco", "docker", "claude")}
	out.Reset()
	if code := runInit(cliArgs{Cmd: "init"}, home, strings.NewReader(wsAnswer+initRest+"y\n"), true, &out, f.deps("linux")); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if len(f.installs) != 1 {
		t.Fatalf("installs = %+v:\n%s", f.installs, out.String())
	}
}

// M2: the unit was installed before, so no install just explained linger: the
// question comes with the same explanation (the one writeLinger prints), once.
func TestInitLingerExplainedWhenAlreadyInstalled(t *testing.T) {
	var want strings.Builder
	writeLingerState(&want, false, true, "alex")
	f := &fakeInit{svcInstalled: true, lingerKnown: true}
	code, out := finishStepWith(t, f, "linux", "n\n", "", svcCfg, 0)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if want.Len() == 0 || !strings.Contains(out, want.String()) {
		t.Fatalf("output lacks the linger explanation %q:\n%s", want.String(), out)
	}
	if strings.Index(out, want.String()) > strings.Index(out, lingerQuestion("alex")) {
		t.Errorf("the explanation comes after the question:\n%s", out)
	}
	// A fresh install prints its own (service install's), so init adds none.
	f = &fakeInit{lingerKnown: true}
	_, out = finishStepWith(t, f, "linux", "y\nn\n", "", svcCfg, 0)
	if strings.Contains(out, "linger: off") {
		t.Errorf("a fresh install, whose output is the install's, got an explanation from init:\n%s", out)
	}
	// Linger already on: no explanation, no question.
	f = &fakeInit{svcInstalled: true, lingerKnown: true, lingerOn: true}
	_, out = finishStepWith(t, f, "linux", "n\n", "", svcCfg, 0)
	if strings.Contains(out, "linger: off") || strings.Contains(out, "Turn on linger") {
		t.Errorf("linger on yet:\n%s", out)
	}
}

func TestInitBoxSetupArgs(t *testing.T) {
	if got, want := initBoxSetupArgs(true), (cliArgs{Cmd: "box", Sub: "setup", AllowUnverifiedImage: true}); got != want {
		t.Errorf("initBoxSetupArgs(true) = %+v, want %+v", got, want)
	}
	if got, want := initBoxSetupArgs(false), (cliArgs{Cmd: "box", Sub: "setup"}); got != want {
		t.Errorf("initBoxSetupArgs(false) = %+v, want %+v", got, want)
	}
}
