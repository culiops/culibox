package box

import (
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
		StateRoot: t.TempDir(), Client: newFake(), PidsLimit: 77, TmpSize: "64m"})
	if err != nil {
		t.Fatal(err)
	}
	got := m.runArgs("ab-box-abc", "/w", nil, false, false, "", "6g", "", nil)
	want := HardeningArgs(Hardening{PidsLimit: 77, TmpSize: "64m", Memory: "6g"})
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

// containsRun reports whether want appears in got as one contiguous run.
func containsRun(got, want []string) bool {
	for i := 0; i+len(want) <= len(got); i++ {
		if slices.Equal(got[i:i+len(want)], want) {
			return true
		}
	}
	return false
}
