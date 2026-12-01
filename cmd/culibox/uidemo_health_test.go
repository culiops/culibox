//go:build uidemo

package main

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/health"
)

// demoClock is a clock the test moves: the disk answer is cached for 30 s, and
// docker's root is learned only after the first storage measurement.
type demoClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *demoClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *demoClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func demoHealthService(t *testing.T, mode string) (*health.Service, *demoClock) {
	t.Helper()
	t.Setenv("AB_UIDEMO_HEALTH", mode)
	clk := &demoClock{t: time.Unix(1_800_000_000, 0)}
	o := health.Options{DataDir: t.TempDir(), Now: clk.Now}
	uidemoHealth(&o)
	return health.New(o), clk
}

func TestUIDemoHealthLow(t *testing.T) {
	s, _ := demoHealthService(t, "low")
	d, ok := s.Banner()
	if !ok || d.Level != health.DiskLow {
		t.Fatalf("Banner = %+v, %v, want a low banner", d, ok)
	}
	if want := gibBytes * 84 / 10; d.FreeBytes != want || d.TotalBytes != 96*gibBytes {
		t.Errorf("banner disk free/total = %d/%d, want %d/%d", d.FreeBytes, d.TotalBytes, want, 96*gibBytes)
	}
}

func TestUIDemoHealthLevels(t *testing.T) {
	for mode, want := range map[string]string{"ok": "", "critical": health.DiskCritical} {
		s, _ := demoHealthService(t, mode)
		d, ok := s.Banner()
		if got := d.Level; (got != want) || ok != (want != "") {
			t.Errorf("%s: Banner = %+v, %v, want level %q", mode, d, ok, want)
		}
	}
}

// The mockup's numbers: the docker role shares the data disk, the clone folder
// sits on its own 458 GiB disk with 212 GiB free, docker's rows are the mockup's.
func TestUIDemoHealthMockupNumbers(t *testing.T) {
	s, clk := demoHealthService(t, "low")
	var snap health.Snapshot
	for i := 0; i < 200; i++ {
		if snap = s.Health(); snap.Storage != nil && !snap.Measuring {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if snap.Measuring {
		t.Fatal("storage never finished measuring")
	}
	clk.Add(time.Minute)
	snap = s.Health()
	var dataRoles []string
	var clones *health.Disk
	for i, d := range snap.Disks {
		if d.Roles[0] == health.RoleData {
			dataRoles = d.Roles
		}
		for _, r := range d.Roles {
			if r == health.RoleClones {
				clones = &snap.Disks[i]
			}
		}
	}
	if strings.Join(dataRoles, ",") != health.RoleData+","+health.RoleDocker {
		t.Errorf("data disk roles = %v, want data and docker (docker root passes its own checks)", dataRoles)
	}
	if clones == nil || clones.TotalBytes != 458*gibBytes || clones.FreeBytes != 212*gibBytes {
		t.Errorf("clones disk = %+v, want 212 of 458 GiB", clones)
	}
	dk := snap.Storage.Docker
	if dk == nil || dk.Unavailable != "" || dk.CuliBoxImages == nil || dk.BoxContainers == nil {
		t.Fatalf("docker = %+v", dk)
	}
	if dk.Images != (health.DockerUse{Bytes: 21_700_000_000, Reclaimable: 14_500_000_000}) ||
		dk.BuildCache.Bytes != 3_100_000_000 || dk.Containers.Bytes != 1_200_000_000 || dk.Volumes.Bytes != 1_100_000_000 ||
		*dk.CuliBoxImages != 8_200_000_000 || *dk.BoxContainers != 900_000_000 {
		t.Errorf("docker numbers = %+v, images-own %d, boxes %d", dk, *dk.CuliBoxImages, *dk.BoxContainers)
	}
}

func TestUIDemoHealthUnknownValueLeavesOptions(t *testing.T) {
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(orig)
	t.Setenv("AB_UIDEMO_HEALTH", "bogus")
	o := health.Options{DataDir: "/x"}
	uidemoHealth(&o)
	if o.Stat != nil || o.Docker != nil || o.DockerView != nil || o.CloneDirs != nil || o.DataDir != "/x" {
		t.Errorf("options changed: %+v", o)
	}
	if n := strings.Count(buf.String(), "uidemo"); n != 1 {
		t.Errorf("logged %d times, want once: %q", n, buf.String())
	}
	buf.Reset()
	t.Setenv("AB_UIDEMO_HEALTH", "")
	uidemoHealth(&o)
	if buf.Len() != 0 || o.Stat != nil {
		t.Errorf("unset variable: touched options or logged %q", buf.String())
	}
}

const gibBytes = int64(1) << 30
