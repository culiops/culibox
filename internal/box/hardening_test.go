package box

import (
	"context"
	"os"
	"slices"
	"strconv"
	"testing"
)

// R4: the hardening of a session box comes from one exported helper, which the
// app step boxes (internal/apps/stepbox) use too, so a step box is never
// weaker. runArgs must carry the helper's flags as one run, in order, for the
// limits it was given.
func TestRunArgsCarryHardeningArgs(t *testing.T) {
	m, err := New(Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: "TEST", IdleTTL: 1,
		StateRoot: t.TempDir(), Client: newFake(), PidsLimit: 77, TmpSize: "64m", CPUs: 1.5})
	if err != nil {
		t.Fatal(err)
	}
	got := m.runArgs("ab-box-abc", "/w", nil, false, false, "", "6g", "", nil)
	want := HardeningArgs(Hardening{PidsLimit: 77, TmpSize: "64m", Memory: "6g", CPUs: 1.5})
	if !containsRun(got, want) {
		t.Fatalf("runArgs does not carry HardeningArgs as one run:\n got %q\nwant run %q", got, want)
	}
}

// Zero limits take the same defaults runArgs always used, and the user is the
// host user: on Linux the box writes host files as their owner, and on macOS
// the VM user carries the same uid (see the step folder test in stepbox).
func TestHardeningArgsDefaults(t *testing.T) {
	got := HardeningArgs(Hardening{})
	uid := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	want := []string{
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,exec,size=" + DefaultTmpSize,
		"--pids-limit", strconv.Itoa(DefaultPidsLimit),
		"--memory", DefaultMemory, "--memory-swap", DefaultMemory,
		"--user", uid,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("HardeningArgs(zero):\n got %q\nwant %q", got, want)
	}
	if BoxUser() != uid {
		t.Fatalf("BoxUser() = %q, want %q", BoxUser(), uid)
	}
}

// box_cpus is part of the hardening, so a step box gets the same CPU cap by
// construction; 0 = no cap, no flag.
func TestHardeningArgsCPUs(t *testing.T) {
	got := HardeningArgs(Hardening{CPUs: 1.25})
	if !slices.Equal(got[len(got)-2:], []string{"--cpus", "1.25"}) {
		t.Fatalf("--cpus 1.25 must end the hardening: %q", got)
	}
	if slices.Contains(HardeningArgs(Hardening{}), "--cpus") {
		t.Fatal("no CPUs, no --cpus")
	}
}

// MemoryCap is the session boxes' own resolved --memory value, for the step
// boxes (never "" or "max").
func TestMemoryCapExported(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	var calls int
	memInfo(f, &calls, strconv.Itoa(8<<30), nil)
	got, err := m.MemoryCap(context.Background())
	if err != nil || got != "4096m" {
		t.Fatalf("MemoryCap = %q, %v; want half of docker's 8 GiB", got, err)
	}
	m.opts.Memory = "6g"
	if got, err := m.MemoryCap(context.Background()); err != nil || got != "6g" {
		t.Fatalf("MemoryCap with box_memory 6g = %q, %v", got, err)
	}
}

// containsRun reports whether want appears in got as one contiguous run.
func containsRun(got, want []string) bool {
	for i := 0; i+len(want) <= len(got); i++ {
		if slices.Equal(got[i:i+len(want)], want) {
			return true
		}
	}
	return false
}
