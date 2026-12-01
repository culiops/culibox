package boxvm

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// colima's stored instance config (<lima instance>/colima.yaml), cut to the
// lines that matter, in the shape colima writes it (its commented template).
// Measured on a Mac (#368, 2026-11-30): a VM made by colima 0.8.1 stores
// `disk: 0` and no rootDisk; one made by colima 0.10.3 stores `disk: 0` and
// `rootDisk: 20`. The provision script's indented `disk:` must never be read.
const colimaState081 = `# Number of CPUs to be allocated to the virtual machine.
# Default: 2
cpu: 4

# Size of the disk in GiB to be allocated to the virtual machine.
# NOTE: value can only be increased after virtual machine has been created.
#
# Default: 100
disk: 0

# Size of the memory in GiB to be allocated to the virtual machine.
# Default: 2
memory: 4
provision:
  - mode: system
    script: |
      disk: 7
`

const colimaState0103 = colimaState081 + `
# Size of the disk in GiB for the root filesystem of the virtual machine.
# This value is ignored if no runtime is in use. i.e. ` + "`none`" + ` runtime.
# Default: 20
rootDisk: 20
`

// limaFile makes a file under the data root's lima home (<root>/vm/_lima),
// sparse when it is large: a disk image's size is all the code reads, plus its
// first bytes (head), which say whether it is raw.
func limaFile(t *testing.T, c Config, rel string, size int64, head string) string {
	t.Helper()
	p := filepath.Join(c.ColimaHome(), "_lima", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(head); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeState(t *testing.T, c Config, s string) string {
	t.Helper()
	p := filepath.Join(c.ColimaHome(), "_lima", "colima-"+Profile, "colima.yaml")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const gib100 = 100 << 30

// vm081 lays out the box VM colima 0.8.1 with lima 1.0.7 made (measured): a
// raw 100 GiB diffdisk, no colima data disk, `disk: 0` in colima's state.
func vm081(t *testing.T, c Config) {
	t.Helper()
	limaFile(t, c, "colima-agent-box/diffdisk", gib100, "")
	limaFile(t, c, "colima-agent-box/basedisk", 344457216, "QFI\xfb")
	writeState(t, c, colimaState081)
}

// One start with colima 0.10.3 and lima 2.3.0 adds `disk -> diffdisk` and
// rewrites lima.yaml to `disk: 0GiB` before it fails (measured): lima itself
// then reports a 0 GiB disk, but the disk file is still 100 GiB.
func vm081AfterFailedStart(t *testing.T, c Config) {
	t.Helper()
	vm081(t, c)
	inst := filepath.Join(c.ColimaHome(), "_lima", "colima-agent-box")
	if err := os.Symlink("diffdisk", filepath.Join(inst, "disk")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inst, "lima.yaml"), []byte("vmType: vz\ndisk: 0GiB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A fresh VM colima 0.10.3 with lima 2.3.0 made (measured): a 20 GiB disk, a
// 0-byte colima data disk under _disks, `rootDisk: 20` in colima's state.
func vm0103(t *testing.T, c Config) {
	t.Helper()
	limaFile(t, c, "colima-agent-box/disk", 20<<30, "")
	limaFile(t, c, "_disks/colima-agent-box/datadisk", 0, "")
	writeState(t, c, colimaState0103)
}

func TestKeepDiskReadsTheSizeFromTheVM(t *testing.T) {
	keep := strings.Replace(colimaState081, "\ndisk: 0\n", "\ndisk: 100\n", 1)
	for name, c := range map[string]struct {
		layout    func(*testing.T, Config)
		args      string // the flags keepDisk adds
		state     string // colima's state afterwards; "" = as it was
		stateMode os.FileMode
	}{
		"made by colima 0.8.1":                    {vm081, "--disk=100", keep, 0o600},
		"after a failed start with colima 0.10.3": {vm081AfterFailedStart, "--disk=100", keep, 0o600},
		"made by colima 0.10.3":                   {vm0103, "", "", 0o644},
		"no VM yet":                               {func(*testing.T, Config) {}, "", "", 0},
		"a qcow2 disk": {func(t *testing.T, c Config) {
			limaFile(t, c, "colima-agent-box/diffdisk", gib100, "QFI\xfb")
			writeState(t, c, colimaState081)
		}, "", "", 0o644},
		"an ASIF disk": {func(t *testing.T, c Config) {
			limaFile(t, c, "colima-agent-box/disk", gib100, "shdw")
			writeState(t, c, colimaState081)
		}, "", "", 0o644},
		"not whole GiB": {func(t *testing.T, c Config) {
			limaFile(t, c, "colima-agent-box/diffdisk", gib100+512, "")
			writeState(t, c, colimaState081)
		}, "", "", 0o644},
		"a directory, not a disk": {func(t *testing.T, c Config) {
			if err := os.MkdirAll(filepath.Join(c.ColimaHome(), "_lima", "colima-agent-box", "diffdisk"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeState(t, c, colimaState081)
		}, "", "", 0o644},
		"a FIFO, not a disk": {func(t *testing.T, c Config) {
			mkfifo(t, filepath.Join(c.ColimaHome(), "_lima", "colima-agent-box", "diffdisk"))
			writeState(t, c, colimaState081)
		}, "", "", 0o644},
		"state already holds the size": {func(t *testing.T, c Config) {
			vm081(t, c)
			writeState(t, c, keep)
		}, "--disk=100", "", 0o644},
		"no colima state": {func(t *testing.T, c Config) {
			limaFile(t, c, "colima-agent-box/diffdisk", gib100, "")
		}, "--disk=100", "", 0},
		"state without a top-level disk": {func(t *testing.T, c Config) {
			vm081(t, c)
			writeState(t, c, strings.Replace(colimaState081, "\ndisk: 0\n", "\n", 1))
		}, "--disk=100", "", 0o644},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Root = shortRoot(t)
			c.layout(t, cfg)
			statePath := filepath.Join(cfg.ColimaHome(), "_lima", "colima-agent-box", "colima.yaml")
			before, _ := os.ReadFile(statePath)
			args, err := cfg.keepDisk()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(args, " "); got != c.args {
				t.Fatalf("args = %q, want %q", got, c.args)
			}
			after, err := os.ReadFile(statePath)
			if c.stateMode == 0 {
				if err == nil {
					t.Fatalf("keepDisk must not create colima's state: %q", after)
				}
				return
			}
			want := c.state
			if want == "" {
				want = string(before)
			}
			if string(after) != want {
				t.Fatalf("colima's state:\n%s\nwant:\n%s", after, want)
			}
			if fi, err := os.Stat(statePath); err != nil || fi.Mode().Perm() != c.stateMode {
				t.Fatalf("state mode = %v (%v), want %v: an unchanged file must not be rewritten", fi.Mode(), err, c.stateMode)
			}
		})
	}
}

func mkfifo(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A state file colima would not write is left as it is: a FIFO (reading it
// would block the start under the VM lock) or one past 1 MiB. The size still
// goes to colima as --disk.
func TestKeepDiskLeavesAnOddStateFileAlone(t *testing.T) {
	big := colimaState081 + strings.Repeat("# padding past what colima writes\n", 32768)
	for name, layout := range map[string]func(*testing.T, Config) string{
		"a FIFO": func(t *testing.T, c Config) string {
			p := filepath.Join(c.ColimaHome(), "_lima", "colima-agent-box", "colima.yaml")
			mkfifo(t, p)
			return ""
		},
		"over 1 MiB": func(t *testing.T, c Config) string {
			writeState(t, c, big)
			return big
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Root = shortRoot(t)
			limaFile(t, cfg, "colima-agent-box/diffdisk", gib100, "")
			want := layout(t, cfg)
			args, err := cfg.keepDisk()
			if err != nil || strings.Join(args, " ") != "--disk=100" {
				t.Fatalf("args = %q, err = %v", args, err)
			}
			p := filepath.Join(cfg.limaInstanceDir(), "colima.yaml")
			fi, err := os.Lstat(p)
			if err != nil {
				t.Fatal(err)
			}
			if want == "" {
				if fi.Mode()&os.ModeNamedPipe == 0 {
					t.Fatalf("the FIFO was replaced: %v", fi.Mode())
				}
				return
			}
			if b, _ := os.ReadFile(p); string(b) != want || fi.Mode().Perm() != 0o644 {
				t.Fatalf("an oversized state file was rewritten (mode %v)", fi.Mode())
			}
		})
	}
}

// A state file with a large CA block in its provision script (32 RSA-4096
// roots make about 80 KB) is still one colima writes, so its disk line is set.
func TestKeepDiskSetsTheDiskLineOfAStateFileWithManyCAs(t *testing.T) {
	cfg := testCfg()
	cfg.Root = shortRoot(t)
	limaFile(t, cfg, "colima-agent-box/diffdisk", gib100, "")
	pem := strings.Repeat("      MIIFazCCA1OgAwIBAgIRAIIQz7DSQONZRGPgu2OCiwAwDQYJKoZIhvcNAQELBQAw\n", 1600)
	p := writeState(t, cfg, colimaState081+"provision:\n  - mode: system\n    script: |\n"+pem)
	args, err := cfg.keepDisk()
	if err != nil || strings.Join(args, " ") != "--disk=100" {
		t.Fatalf("args = %q, err = %v", args, err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 100<<10 || !strings.Contains(string(b), "\ndisk: 100\n") {
		t.Fatalf("a %d-byte state file did not get disk: 100", len(b))
	}
}

// limaRunner is fakeRunner over a lima home: it records colima's state at
// each start, and a delete removes the instance, as `colima delete` does.
type limaRunner struct {
	fakeRunner
	inst         string
	stateAtStart []string
}

func (r *limaRunner) Run(ctx context.Context, env []string, bin string, args ...string) (string, error) {
	switch args[0] {
	case "start":
		b, _ := os.ReadFile(filepath.Join(r.inst, "colima.yaml"))
		r.mu.Lock()
		r.stateAtStart = append(r.stateAtStart, string(b))
		r.mu.Unlock()
	case "delete":
		if err := os.RemoveAll(r.inst); err != nil {
			return "", err
		}
	}
	return r.fakeRunner.Run(ctx, env, bin, args...)
}

// setUpVM081 is a set-up VM whose lima instance colima 0.8.1 made, stopped.
func setUpVM081(t *testing.T) (*VM, *limaRunner) {
	t.Helper()
	r := &limaRunner{}
	v := setUpVM(t, r)
	r.inst = filepath.Join(v.Config().ColimaHome(), "_lima", "colima-agent-box")
	vm081(t, v.Config())
	r.running.Store(false)
	r.mu.Lock()
	r.calls, r.stateAtStart = nil, nil
	r.mu.Unlock()
	return v, r
}

func lastStart(t *testing.T, r *limaRunner) (string, string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	start := ""
	for _, c := range r.calls {
		if strings.HasPrefix(c, "start ") {
			start = c
		}
	}
	if start == "" || len(r.stateAtStart) == 0 {
		t.Fatalf("no start: %q", r.calls)
	}
	return start, r.stateAtStart[len(r.stateAtStart)-1]
}

// Every start of the VM keeps its disk: a spawn's start, box setup's and the
// folder apply's (#368).
func TestEveryStartKeepsAnOldVMsDisk(t *testing.T) {
	for name, start := range map[string]func(*VM) error{
		"spawn": func(v *VM) error { _, err := v.EnsureRunning(context.Background()); return err },
		"box setup": func(v *VM) error {
			return v.Provision(context.Background(), false, io.Discard)
		},
		"folder apply": func(v *VM) error { return v.ApplyMounts(context.Background(), ApplyHooks{}) },
	} {
		t.Run(name, func(t *testing.T) {
			v, r := setUpVM081(t)
			if err := start(v); err != nil {
				t.Fatal(err)
			}
			got, state := lastStart(t, r)
			if want := strings.Join(v.Config().StartArgs(), " ") + " --disk=100"; got != want {
				t.Fatalf("start = %q, want %q", got, want)
			}
			if !strings.Contains(state, "\ndisk: 100\n") {
				t.Fatalf("colima's state must hold the size before the start:\n%s", state)
			}
		})
	}
}

// A recreate deletes the VM first, so the new one starts at colima's size.
func TestRecreateStartsAFreshDisk(t *testing.T) {
	v, r := setUpVM081(t)
	if err := v.Provision(context.Background(), true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, _ := lastStart(t, r); got != strings.Join(v.Config().StartArgs(), " ") {
		t.Fatalf("start after a recreate = %q, want StartArgs only", got)
	}
}

// A size CuliBox read but could not store does not start colima, which would
// shrink the disk and fail with advice to delete the VM.
func TestKeepDiskWriteFailureStopsTheStart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through the read-only folder")
	}
	v, r := setUpVM081(t)
	if err := os.Chmod(r.inst, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(r.inst, 0o700) })
	_, err := v.EnsureRunning(context.Background())
	if !errors.Is(err, ErrStartFailed) || !strings.Contains(err.Error(), "100 GiB") {
		t.Fatalf("err = %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if strings.HasPrefix(c, "start ") {
			t.Fatalf("colima must not start: %q", r.calls)
		}
	}
}
