package health

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

func settled(t *testing.T, s *Service) Snapshot {
	t.Helper()
	s.Health()
	waitFor(t, "storage", func() bool { return !s.Health().Measuring })
	return s.Health()
}

func TestServiceHealthNoNames(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "accounts", "AKIAPLANTEDSECRET.json"), 4096)
	writeFile(t, filepath.Join(root, "boxstate", "ab-box-1", ".claude", "acme-secret-repo", "x"), 4096)
	writeFile(t, filepath.Join(root, "boxstate", ".kept", "customer-prod-keys", "y"), 4096)
	clones := t.TempDir()
	writeFile(t, filepath.Join(clones, "secret-customer-repo", "main.go"), 4096)
	s := New(Options{DataDir: root, CloneDirs: func() []string { return []string{filepath.Join(clones, "secret-customer-repo")} }})
	snap := settled(t, s)
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"AKIAPLANTEDSECRET", "acme-secret-repo", "customer-prod-keys", "secret-customer-repo", root, clones} {
		if strings.Contains(string(b), bad) {
			t.Errorf("snapshot JSON leaks %q: %s", bad, b)
		}
	}
	if snap.Schema != Schema || snap.Storage == nil || snap.Disks == nil {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestServiceHealthNeverWaits(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	// The docker call blocks; Health must still answer at once.
	s := New(Options{DataDir: t.TempDir(), Docker: blockingDocker{release}})
	start := time.Now()
	snap := s.Health()
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("Health took %v", d)
	}
	if !snap.Measuring || snap.Storage == nil || !snap.Storage.Measuring {
		t.Errorf("first snapshot = %+v, want Measuring", snap)
	}
}

type blockingDocker struct{ release chan struct{} }

func (b blockingDocker) Stdout(ctx context.Context, _ []string) (string, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return "", ctx.Err()
}

func TestServiceVMStopped(t *testing.T) {
	f := &fakeDocker{out: map[string]string{"system df": dfJSON}}
	s := New(Options{
		DataDir: t.TempDir(), Darwin: true, Docker: f,
		VMState: func(context.Context) string { return "stopped" },
	})
	snap := settled(t, s)
	if snap.Storage.Docker == nil || snap.Storage.Docker.Unavailable != "box VM stopped" {
		t.Errorf("Docker = %+v, want Unavailable %q", snap.Storage.Docker, "box VM stopped")
	}
	if snap.Storage.Docker.Scope != ScopeCuliBox {
		t.Errorf("scope = %q, want %q on macOS", snap.Storage.Docker.Scope, ScopeCuliBox)
	}
	if len(f.calls) != 0 {
		t.Errorf("docker saw calls with the VM stopped: %q", f.calls)
	}
}

func TestServiceLinuxScopeIsMachine(t *testing.T) {
	f := &fakeDocker{out: map[string]string{"system df": dfJSON}}
	s := New(Options{DataDir: t.TempDir(), Docker: f})
	snap := settled(t, s)
	if snap.Storage.Docker == nil || snap.Storage.Docker.Scope != ScopeMachine || snap.Storage.Docker.Unavailable != "" {
		t.Errorf("Docker = %+v", snap.Storage.Docker)
	}
}

func TestServiceDiskAndBanner(t *testing.T) {
	stat := func(string) (int64, int64, uint64, error) { return 3 * gib, 100 * gib, 1, nil }
	s := New(Options{DataDir: t.TempDir(), Stat: stat})
	rep := s.Disk()
	if len(rep.Disks) != 1 || rep.Disks[0].Level != DiskLow {
		t.Fatalf("disk = %+v", rep)
	}
	d, ok := s.Banner()
	if !ok || d.Level != DiskLow {
		t.Errorf("banner = %+v, %v", d, ok)
	}
}

func TestServiceVMDiskPassedThrough(t *testing.T) {
	vm := Disk{Roles: []string{RoleVMDisk}, TotalBytes: 100 * gib, FreeBytes: gib, Level: DiskCritical}
	stat := func(string) (int64, int64, uint64, error) { return 50 * gib, 100 * gib, 1, nil }
	s := New(Options{DataDir: t.TempDir(), Stat: stat, VMDisk: func() (Disk, bool) { return vm, true }})
	rep := s.Disk()
	if len(rep.Disks) != 2 || !hasRole(rep.Disks[1], RoleVMDisk) {
		t.Errorf("disks = %+v, want data then vm-disk", rep.Disks)
	}
	if d, ok := s.Banner(); !ok || !hasRole(d, RoleVMDisk) {
		t.Errorf("banner = %+v, %v", d, ok)
	}
}

func TestServiceDockerRootFeedsDisk(t *testing.T) {
	dockerDir := t.TempDir()
	f := &fakeDocker{out: map[string]string{"system df": dfJSON, "info --format": dockerDir}}
	clk := newLockedClock()
	var statted []string
	stat := func(p string) (int64, int64, uint64, error) {
		statted = append(statted, p)
		return 50 * gib, 100 * gib, uint64(len(p)), nil
	}
	s := New(Options{
		DataDir: t.TempDir(), Docker: f, Stat: stat, Now: clk.Now,
		DockerView: func(context.Context) (box.DaemonView, error) { return box.DaemonView{}, nil },
	})
	if p := s.Paths(); p["docker"] != "" {
		t.Errorf("docker path known before T2: %v", p)
	}
	settled(t, s)
	if got := s.Paths()["docker"]; got != dockerDir {
		t.Errorf("Paths[docker] = %q, want %q", got, dockerDir)
	}
	clk.Advance(31 * time.Second) // past the 30 s disk cache, short of the storage TTL
	statted = nil
	var hasDocker bool
	for _, d := range s.Disk().Disks {
		hasDocker = hasDocker || hasRole(d, RoleDocker)
	}
	if !hasDocker {
		t.Error("Disk() has no docker-role row once T2 learned the root")
	}
	var saw bool
	for _, p := range statted {
		saw = saw || p == dockerDir
	}
	if !saw {
		t.Errorf("the disk checker never read the docker root %q: %q", dockerDir, statted)
	}
}

func TestServicePaths(t *testing.T) {
	data := t.TempDir()
	same := filepath.Join(data, "work", "r1")
	other := filepath.Join("/other-fs", "clones", "r2")
	stat := func(p string) (int64, int64, uint64, error) {
		if strings.HasPrefix(p, "/other-fs") {
			return 1, 1, 2, nil
		}
		return 1, 1, 1, nil
	}
	s := New(Options{DataDir: data, Stat: stat, CloneDirs: func() []string { return []string{same, other} }})
	p := s.Paths()
	if p["data"] != data {
		t.Errorf("data = %q", p["data"])
	}
	if p["clones"] != filepath.Dir(other) {
		t.Errorf("clones = %q, want %q", p["clones"], filepath.Dir(other))
	}
	if _, ok := p["docker"]; ok {
		t.Errorf("docker present before it is known: %v", p)
	}
	s = New(Options{DataDir: data, Stat: stat, CloneDirs: func() []string { return []string{same} }})
	if _, ok := s.Paths()["clones"]; ok {
		t.Error("clones listed although they share the data filesystem")
	}
}

func TestServiceAnalyticsDBResolved(t *testing.T) {
	real := resolveRoot(t.TempDir()) // macOS: /var is /private/var
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	s := New(Options{DataDir: t.TempDir(), AnalyticsDB: filepath.Join(link, "a.db")})
	got := s.extraDB()
	want := []string{filepath.Join(real, "a.db"), filepath.Join(real, "a.db-wal"), filepath.Join(real, "a.db-shm")}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("extraDB = %q, want %q", got, want)
	}
	if New(Options{DataDir: "/x"}).extraDB() != nil {
		t.Error("extraDB without analytics.db_path should be nil")
	}
}
