package boxvm

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/vmshares"
)

// startSnapshotRunner is a fakeRunner that records, at `colima start`, the
// mounts the VM's colima.yaml held at that moment (what colima would read).
type startSnapshotRunner struct {
	*fakeRunner
	yaml        string
	atStart     []Mount
	libraryDir  bool
	startedOnce bool
}

func (s *startSnapshotRunner) Run(ctx context.Context, env []string, bin string, args ...string) (string, error) {
	if args[0] == "start" && !s.startedOnce {
		s.startedOnce = true
		s.atStart, _ = ReadMounts(s.yaml)
		_, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(s.yaml))), "library-sessions"))
		s.libraryDir = err == nil
	}
	return s.fakeRunner.Run(ctx, env, bin, args...)
}

// olderFourVM is a stopped VM set up by the build that shared four data folders
// and the given user shares, stamped as that build stamped it.
func olderFourVM(t *testing.T, applied []vmshares.Share) (*VM, *startSnapshotRunner) {
	t.Helper()
	fr := &fakeRunner{}
	root := shortRoot(t)
	c := Config{Root: root, Home: "/Users/a", ColimaBin: "/c", DockerBin: "/d", CPUs: 4, MemoryGiB: 4, BrokerPort: 9071, EgressPort: 9072}
	r := &startSnapshotRunner{fakeRunner: fr}
	v := NewVM(c, r)
	v.SetShares(applied)
	c = v.Config()
	older := coreDataMounts(c.Root)
	for _, s := range c.Shares {
		older = append(older, Mount{s.Path, s.Mode == vmshares.RW})
	}
	y, err := renderYAML(c, older)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.ProfileDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.YAMLPath(), y, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.StampPath(), []byte(yamlHash(y)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.yaml = c.YAMLPath()
	return v, r
}

func captureBoxvmLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

// #438 F3: a stopped VM whose only difference from what CuliBox wants is a data
// folder it lacks gets that folder written before the start, with no Apply.
func TestEnsureRunningAddsAMissingDataFolderToAStoppedVM(t *testing.T) {
	logs := captureBoxvmLog(t)
	v, r := olderFourVM(t, newShares)
	var hooked [][]Mount
	v.SetDataMountsHook(func(m []Mount) error { hooked = append(hooked, m); return nil })
	if started, err := v.EnsureRunning(context.Background()); err != nil || !started {
		t.Fatalf("EnsureRunning = %v %v", started, err)
	}
	c := v.Config()
	if len(r.atStart) != 7 || r.atStart[4] != (Mount{filepath.Join(c.Root, "library-sessions"), false}) {
		t.Fatalf("mounts at the start = %v, want the five data mounts then the shares", r.atStart)
	}
	if !r.libraryDir {
		t.Error("the Library folder did not exist when the VM started")
	}
	if len(hooked) != 1 || len(hooked[0]) != 1 || hooked[0][0].Location != filepath.Join(c.Root, "library-sessions") {
		t.Errorf("hook = %v, want one call naming the Library folder", hooked)
	}
	if k, _ := v.DriftKind(); k != DriftNone {
		t.Errorf("after the start drift = %v", k)
	}
	if !strings.Contains(logs.String(), "library-sessions") || !strings.Contains(logs.String(), "box VM") {
		t.Errorf("no plain log line: %q", logs.String())
	}
}

func TestEnsureRunningLeavesTheListAloneUnlessOnlyADataFolderIsMissing(t *testing.T) {
	cases := map[string]func(t *testing.T) (*VM, *startSnapshotRunner){
		"user edits pending": func(t *testing.T) (*VM, *startSnapshotRunner) {
			v, r := olderFourVM(t, newShares[:1])
			v.SetShares(newShares) // saved list has one more than the VM
			return v, r
		},
		"user removed a share": func(t *testing.T) (*VM, *startSnapshotRunner) {
			v, r := olderFourVM(t, newShares)
			v.SetShares(newShares[:1])
			return v, r
		},
		"a share switched mode": func(t *testing.T) (*VM, *startSnapshotRunner) {
			v, r := olderFourVM(t, newShares)
			v.SetShares([]vmshares.Share{{Path: newShares[0].Path, Mode: vmshares.RO}, newShares[1]})
			return v, r
		},
		"other drift": func(t *testing.T) (*VM, *startSnapshotRunner) {
			v, r := olderFourVM(t, newShares)
			v.cfg.CPUs = 8
			return v, r
		},
		"whole home applied": func(t *testing.T) (*VM, *startSnapshotRunner) {
			r := &fakeRunner{}
			v := oldVM(t, false, r)
			sr := &startSnapshotRunner{fakeRunner: r, yaml: v.Config().YAMLPath()}
			v.r = sr
			return v, sr
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			v, r := mk(t)
			before, _ := os.ReadFile(v.Config().YAMLPath())
			hooked := 0
			v.SetDataMountsHook(func([]Mount) error { hooked++; return nil })
			if _, err := v.EnsureRunning(context.Background()); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(v.Config().YAMLPath())
			if !bytes.Equal(before, after) {
				t.Errorf("the folder list was rewritten:\n%s", after)
			}
			if hooked != 0 {
				t.Errorf("the hook ran %d times", hooked)
			}
			if _, err := os.Stat(filepath.Join(v.Config().Root, "library-sessions")); err == nil {
				t.Error("the Library folder was made")
			}
			_ = r
		})
	}
}

func TestEnsureRunningDoesNotTouchARunningVM(t *testing.T) {
	v, r := olderFourVM(t, newShares)
	r.running.Store(true)
	before, _ := os.ReadFile(v.Config().YAMLPath())
	v.SetDataMountsHook(func([]Mount) error { t.Error("hook ran for a running VM"); return nil })
	if _, err := v.EnsureRunning(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(v.Config().YAMLPath())
	if !bytes.Equal(before, after) || r.startN.Load() != 0 {
		t.Fatalf("a running VM's list was rewritten or restarted (starts %d)", r.startN.Load())
	}
}

// The audit row comes first: a hook that refuses (no audit store) leaves the
// list as it was, and the VM still starts, as before.
func TestEnsureRunningHookRefusalKeepsTheOldListAndStillStarts(t *testing.T) {
	v, r := olderFourVM(t, newShares)
	before, _ := os.ReadFile(v.Config().YAMLPath())
	v.SetDataMountsHook(func([]Mount) error { return errors.New("no audit store") })
	started, err := v.EnsureRunning(context.Background())
	if err != nil || !started {
		t.Fatalf("EnsureRunning = %v %v", started, err)
	}
	after, _ := os.ReadFile(v.Config().YAMLPath())
	if !bytes.Equal(before, after) || len(r.atStart) != 6 {
		t.Fatalf("list rewritten after a refused hook: %v", r.atStart)
	}
}

func TestEnsureRunningSkipsWhileAnotherApplyHoldsTheLock(t *testing.T) {
	v, r := olderFourVM(t, newShares)
	unlock, err := lockApply(v.Config().ApplyLockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := v.EnsureRunning(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.atStart) != 6 {
		t.Fatalf("mounts at the start = %v, want the unchanged six", r.atStart)
	}
}
