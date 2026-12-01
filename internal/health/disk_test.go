package health

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	g := float64(gib)
	cases := []struct {
		size, free float64 // GiB
		want       string
	}{
		{96, 8.4, DiskLow}, {96, 9.7, DiskOK}, {96, 1.9, DiskCritical},
		{1024, 19, DiskLow}, {1024, 21, DiskOK}, {1024, 4.9, DiskCritical}, {1024, 6, DiskLow},
		{30, 4.9, DiskLow}, {30, 0.9, DiskCritical},
		{4, 3.9, DiskLow},
	}
	for _, c := range cases {
		got := Classify(int64(c.free*g), int64(c.size*g))
		if got != c.want {
			t.Errorf("Classify(free %.1f, size %.0f GiB) = %q, want %q", c.free, c.size, got, c.want)
		}
	}
}

func TestClassifyCriticalImpliesLow(t *testing.T) {
	for _, size := range []int64{4, 30, 96, 250, 1024, 8192} {
		total := size * gib
		for free := int64(0); free <= total; free += gib / 8 {
			if Classify(free, total) == DiskCritical && free >= max(5*gib, min(total/10, 20*gib)) {
				t.Fatalf("size %d GiB free %d: critical but not below the low line", size, free)
			}
		}
	}
}

type fakeStat struct {
	dev   map[string]uint64
	err   map[string]error
	calls map[string]int
}

func (f *fakeStat) stat(path string) (int64, int64, uint64, error) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[path]++
	if e := f.err[path]; e != nil {
		return 0, 0, 0, e
	}
	return 50 * gib, 100 * gib, f.dev[path], nil
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newTestChecker(f *fakeStat, clk *fakeClock, mod func(*DiskOptions)) *DiskChecker {
	o := DiskOptions{
		DataDir:    "/data",
		CloneDirs:  func() []string { return []string{"/clones"} },
		DockerRoot: func() string { return "/docker" },
		Stat:       f.stat,
		Now:        clk.now,
	}
	if mod != nil {
		mod(&o)
	}
	return NewDiskChecker(o)
}

func TestDiskCheckerDedupesByDevice(t *testing.T) {
	f := &fakeStat{dev: map[string]uint64{"/data": 1, "/docker": 1, "/clones": 2}}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	r := newTestChecker(f, clk, nil).Check()
	if len(r.Disks) != 2 {
		t.Fatalf("want 2 rows, got %+v", r.Disks)
	}
	if want := []string{RoleData, RoleDocker}; !reflect.DeepEqual(r.Disks[0].Roles, want) {
		t.Errorf("row 0 roles = %v, want %v", r.Disks[0].Roles, want)
	}
	if want := []string{RoleClones}; !reflect.DeepEqual(r.Disks[1].Roles, want) {
		t.Errorf("row 1 roles = %v, want %v", r.Disks[1].Roles, want)
	}
	if r.Schema != Schema || !r.At.Equal(clk.t) {
		t.Errorf("schema/at = %d %v", r.Schema, r.At)
	}
	if d := r.Disks[0]; d.Level != DiskOK || d.TotalBytes != 100*gib || d.FreeBytes != 50*gib {
		t.Errorf("row 0 = %+v", d)
	}
}

func TestDiskCheckerCaches30s(t *testing.T) {
	f := &fakeStat{dev: map[string]uint64{"/data": 1, "/docker": 2, "/clones": 3}}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	c := newTestChecker(f, clk, nil)
	c.Check()
	clk.t = clk.t.Add(29 * time.Second)
	c.Check()
	for p, n := range f.calls {
		if n != 1 {
			t.Errorf("%s statted %d times within 29 s, want 1", p, n)
		}
	}
	clk.t = clk.t.Add(2 * time.Second)
	c.Check()
	for p, n := range f.calls {
		if n != 2 {
			t.Errorf("%s statted %d times after 31 s, want 2", p, n)
		}
	}
}

func TestDiskCheckerUnavailable(t *testing.T) {
	f := &fakeStat{dev: map[string]uint64{"/data": 1, "/clones": 2}, err: map[string]error{"/docker": errors.New("boom /secret/path")}}
	r := newTestChecker(f, &fakeClock{t: time.Unix(1000, 0)}, nil).Check()
	if len(r.Disks) != 3 {
		t.Fatalf("want 3 rows, got %+v", r.Disks)
	}
	d := r.Disks[2]
	if !reflect.DeepEqual(d.Roles, []string{RoleDocker}) || d.Unavailable != "could not read free space" ||
		d.TotalBytes != 0 || d.Level != "" {
		t.Errorf("unavailable row = %+v", d)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "secret") {
		t.Errorf("error text leaked into JSON: %s", b)
	}
}

func TestDiskCheckerNeverNilSlices(t *testing.T) {
	f := &fakeStat{}
	c := newTestChecker(f, &fakeClock{t: time.Unix(1000, 0)}, func(o *DiskOptions) {
		o.DataDir = ""
		o.CloneDirs = nil
		o.DockerRoot = nil
	})
	r := c.Check()
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"disks":[]`) {
		t.Errorf("empty report JSON = %s", b)
	}
	f2 := &fakeStat{err: map[string]error{"/data": errors.New("x")}}
	r = newTestChecker(f2, &fakeClock{t: time.Unix(1000, 0)}, nil).Check()
	if r.Disks[0].Roles == nil {
		t.Error("Roles is nil")
	}
}

func TestDiskCheckerVMDiskAppended(t *testing.T) {
	f := &fakeStat{dev: map[string]uint64{"/data": 1, "/docker": 1, "/clones": 1}}
	vm := Disk{Roles: []string{RoleVMDisk}, TotalBytes: 60 * gib, FreeBytes: 3 * gib, Level: DiskLow}
	r := newTestChecker(f, &fakeClock{t: time.Unix(1000, 0)}, func(o *DiskOptions) {
		o.VMDisk = func() (Disk, bool) { return vm, true }
	}).Check()
	if len(r.Disks) != 2 || !reflect.DeepEqual(r.Disks[1], vm) {
		t.Fatalf("rows = %+v", r.Disks)
	}
}

func TestBannerIgnoresStaleVM(t *testing.T) {
	f := &fakeStat{dev: map[string]uint64{"/data": 1}}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	vm := Disk{Roles: []string{RoleVMDisk}, TotalBytes: 60 * gib, FreeBytes: gib / 2, Level: DiskCritical}
	vmOK := false
	c := newTestChecker(f, clk, func(o *DiskOptions) {
		o.CloneDirs, o.DockerRoot = nil, nil
		o.VMDisk = func() (Disk, bool) { return vm, vmOK }
	})
	if d, ok := c.Banner(); ok {
		t.Errorf("healthy data disk and stale VM: banner %+v", d)
	}
	vmOK = true
	clk.t = clk.t.Add(31 * time.Second) // past the cache
	if d, ok := c.Banner(); !ok || d.Level != DiskCritical || d.Roles[0] != RoleVMDisk {
		t.Errorf("fresh critical VM disk: banner %+v %v", d, ok)
	}
}

func TestBannerWorstOfData(t *testing.T) {
	c := NewDiskChecker(DiskOptions{DataDir: "/data", Now: (&fakeClock{t: time.Unix(1000, 0)}).now,
		Stat: func(p string) (int64, int64, uint64, error) { return 8 * gib, 96 * gib, 1, nil }})
	if d, ok := c.Banner(); !ok || d.Level != DiskLow || d.Roles[0] != RoleData {
		t.Errorf("banner = %+v %v", d, ok)
	}
}

func TestStatDiskNearestAncestor(t *testing.T) {
	dir := t.TempDir()
	free, total, dev, err := StatDisk(dir + "/not/created/yet")
	if err != nil {
		t.Fatal(err)
	}
	f2, t2, d2, err := StatDisk(dir)
	if err != nil || dev != d2 || total != t2 || total <= 0 || free < 0 || f2 < 0 {
		t.Errorf("ancestor %d/%d dev %d vs dir %d/%d dev %d err %v", free, total, dev, f2, t2, d2, err)
	}
}

func TestDiskCheckerZeroSizeIsUnavailable(t *testing.T) {
	c := NewDiskChecker(DiskOptions{DataDir: "/data", Now: (&fakeClock{t: time.Unix(1000, 0)}).now,
		Stat: func(string) (int64, int64, uint64, error) { return 0, 0, 1, nil }})
	r := c.Check()
	if len(r.Disks) != 1 || r.Disks[0].Level != "" || r.Disks[0].Unavailable != "could not read free space" ||
		r.Disks[0].TotalBytes != 0 {
		t.Errorf("zero-size row = %+v", r.Disks)
	}
	if d, ok := c.Banner(); ok {
		t.Errorf("zero-size filesystem raised a banner: %+v", d)
	}
}

func TestDiskCheckerReturnsCopies(t *testing.T) {
	f := &fakeStat{dev: map[string]uint64{"/data": 1, "/docker": 1, "/clones": 2}}
	c := newTestChecker(f, &fakeClock{t: time.Unix(1000, 0)}, nil)
	r := c.Check()
	r.Disks[0].Roles[0] = "mutated"
	r.Disks[0].Level = "mutated"
	r.Disks = r.Disks[:1]
	r2 := c.Check()
	if len(r2.Disks) != 2 || r2.Disks[0].Roles[0] != RoleData || r2.Disks[0].Level != DiskOK {
		t.Errorf("cache mutated through Check: %+v", r2.Disks)
	}
	low := NewDiskChecker(DiskOptions{DataDir: "/data", Now: (&fakeClock{t: time.Unix(1000, 0)}).now,
		Stat: func(string) (int64, int64, uint64, error) { return 8 * gib, 96 * gib, 1, nil }})
	b, _ := low.Banner()
	b.Roles[0] = "mutated"
	if b2, _ := low.Banner(); b2.Roles[0] != RoleData {
		t.Errorf("cache mutated through Banner: %+v", b2)
	}
}

func TestBannerRanksWorstOfDataAndVM(t *testing.T) {
	for _, c := range []struct{ data, vm, want string }{
		{DiskLow, DiskCritical, DiskCritical},
		{DiskCritical, DiskLow, DiskCritical},
	} {
		free := map[string]int64{DiskLow: 8 * gib, DiskCritical: gib / 2}[c.data]
		vm := Disk{Roles: []string{RoleVMDisk}, TotalBytes: 96 * gib, Level: c.vm}
		ck := NewDiskChecker(DiskOptions{DataDir: "/data", Now: (&fakeClock{t: time.Unix(1000, 0)}).now,
			Stat:   func(string) (int64, int64, uint64, error) { return free, 96 * gib, 1, nil },
			VMDisk: func() (Disk, bool) { return vm, true }})
		d, ok := ck.Banner()
		if !ok || d.Level != c.want {
			t.Errorf("data %s + vm %s: banner %+v %v, want %s", c.data, c.vm, d, ok, c.want)
		}
	}
}
