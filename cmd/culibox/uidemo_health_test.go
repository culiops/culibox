//go:build uidemo

package main

import (
	"bytes"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/health"
	"github.com/culiops/culibox/internal/procinfo"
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

// atcap: the live sessions ordered by id are the boxed-at-cap one, a host one
// and a calm boxed one, however the map is ordered; chromium is the biggest
// process of the capped box.
func TestUIDemoHealthAtCap(t *testing.T) {
	t.Setenv("AB_UIDEMO_HEALTH", "atcap")
	me := os.Getpid()
	o := health.Options{
		DataDir: t.TempDir(),
		Procs: func() ([]procinfo.Proc, error) {
			return []procinfo.Proc{{PID: me, PPID: 1, Comm: "culibox", RSS: 1 << 20}}, nil
		},
		SessionPids: func() map[string]int { return map[string]int{"sh-3": me, "sh-1": me, "sh-2": me} },
	}
	uidemoHealth(&o)
	svc := health.New(o)
	l, ok := svc.Procs("sh-1") // watched before the first sample: its list comes with it
	if !ok || !l.Measuring {
		t.Fatalf("first Procs = %+v, %v, want measuring", l, ok)
	}
	var r health.Resources
	for i := 0; i < 200; i++ {
		if r = svc.Resources(); !r.Measuring && len(r.BoxTop) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(r.BoxTop) != 1 || r.BoxTop[0].Comm != "chromium" || r.BoxTop[0].Box != demoBoxCapped || r.BoxTop[0].RSS != 4500*1024*1024 {
		t.Fatalf("BoxTop = %+v, want chromium 4.5 GB in %s", r.BoxTop, demoBoxCapped)
	}
	byID := map[string]health.SessionUsage{}
	for _, s := range r.Sessions {
		byID[s.ID] = s
	}
	if s := byID["sh-1"]; s.Box != demoBoxCapped || s.RSS == nil || *s.RSS != 56*gibBytes/10 {
		t.Errorf("sh-1 = %+v, want boxed in %s at 5.6 GiB", s, demoBoxCapped)
	}
	if s := byID["sh-2"]; s.Box != "" || s.Unavailable != "" {
		t.Errorf("sh-2 = %+v, want a host session", s)
	}
	if s := byID["sh-3"]; s.Box != demoBoxCalm || s.RSS == nil || *s.RSS != 12*gibBytes/10 {
		t.Errorf("sh-3 = %+v, want boxed in %s at 1.2 GiB", s, demoBoxCalm)
	}
	for _, b := range r.Boxes {
		if want := b.Name == demoBoxCapped; b.AtCap != want || b.Unavailable != "" {
			t.Errorf("box %s = %+v, want at cap %v", b.Name, b, want)
		}
		if b.Name == demoBoxCapped && (b.PSIFullAvg60 == nil || *b.PSIFullAvg60 != 50 || b.MemCap == nil || *b.MemCap != 57*gibBytes/10) {
			t.Errorf("capped box = %+v, want PSI 50 and a 5.7 GiB cap", b)
		}
	}
	l, _ = svc.Procs("sh-1")
	if l.Unavailable != "" || !l.Boxed || len(l.Procs) != 8 || l.Procs[0].Comm != "chromium" || l.Procs[0].State != "D" {
		t.Errorf("sh-1 list = %+v, want the mockup's 8 box rows, chromium first, waiting (D)", l)
	}
}

// The first live session is the lowest id, not whichever the map yields.
func TestUIDemoSessionBoxesAreDeterministic(t *testing.T) {
	base := func() map[string]string { return map[string]string{"c": "", "a": "", "d": "", "b": ""} }
	f := demoSessionBoxes(base, nil)
	for i := 0; i < 50; i++ {
		got := f()
		if got["a"] != demoBoxCapped || got["b"] != "" || got["c"] != demoBoxCalm || got["d"] != "" {
			t.Fatalf("run %d: %v", i, got)
		}
	}
}
