package health

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const gib = int64(1) << 30

// diskCacheTTL is how long a Check result is served without touching the disks.
const diskCacheTTL = 30 * time.Second

// Classify is the disk level for free bytes on a filesystem of total bytes.
// low: free < max(5 GiB, min(10 % of size, 20 GiB)); critical: free <
// max(1 GiB, min(2 % of size, 5 GiB)). Critical is capped at 5 GiB so that it
// always implies low (2 % of a 1 TiB disk would exceed the 20 GiB low cap).
func Classify(free, total int64) string {
	low := max(5*gib, min(total/10, 20*gib))
	crit := max(gib, min(total/50, 5*gib))
	switch {
	case free < crit:
		return DiskCritical
	case free < low:
		return DiskLow
	}
	return DiskOK
}

// DiskStat reads the free and total bytes of the filesystem holding path and
// that filesystem's device id.
type DiskStat func(path string) (free, total int64, dev uint64, err error)

// StatDisk is the real DiskStat. A path that does not exist yet is measured
// at its nearest existing ancestor (that is where it will be created).
// Statfs and Stat field types differ between Linux and macOS, so every term
// goes through uint64 (same as internal/clone/statfs.go, duplicated small).
func StatDisk(path string) (int64, int64, uint64, error) {
	cur := filepath.Clean(path)
	for {
		if _, err := os.Stat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return 0, 0, 0, fmt.Errorf("no existing ancestor of %s", path)
		}
		cur = parent
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(cur, &fs); err != nil {
		return 0, 0, 0, fmt.Errorf("statfs %s: %w", cur, err)
	}
	var st unix.Stat_t
	if err := unix.Stat(cur, &st); err != nil {
		return 0, 0, 0, fmt.Errorf("stat %s: %w", cur, err)
	}
	return clampInt64(uint64(fs.Bavail) * uint64(fs.Bsize)),
		clampInt64(uint64(fs.Blocks) * uint64(fs.Bsize)),
		uint64(st.Dev), nil
}

func clampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// DiskOptions are the sources of a DiskChecker. Empty or nil sources are
// skipped.
type DiskOptions struct {
	DataDir    string
	CloneDirs  func() []string
	DockerRoot func() string
	// VMDisk returns the free space inside the box VM (macOS) and whether the
	// reading is fresh. Its row is appended as given, never deduplicated.
	VMDisk func() (Disk, bool)
	Stat   DiskStat
	Now    func() time.Time
}

// DiskChecker is the T0 check: statfs only, cached for 30 s.
type DiskChecker struct {
	o DiskOptions

	mu     sync.Mutex
	at     time.Time
	report DiskReport
}

// NewDiskChecker returns a checker; a nil Stat or Now gets the real one.
func NewDiskChecker(o DiskOptions) *DiskChecker {
	if o.Stat == nil {
		o.Stat = StatDisk
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &DiskChecker{o: o}
}

// Check returns the disk report: one row per filesystem (deduplicated by
// device, roles merged, the data row first), then the vm-disk row when fresh.
// A filesystem that cannot be read gets a row with Unavailable set and no
// level, never "ok". Slices are never nil.
func (c *DiskChecker) Check() DiskReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return copyReport(c.checkLocked())
}

// copyReport deep-copies the slices so a caller cannot mutate the cache.
func copyReport(r DiskReport) DiskReport {
	disks := make([]Disk, len(r.Disks))
	for i, d := range r.Disks {
		d.Roles = append([]string{}, d.Roles...)
		disks[i] = d
	}
	r.Disks = disks
	return r
}

func (c *DiskChecker) checkLocked() DiskReport {
	now := c.o.Now()
	if !c.at.IsZero() && now.Sub(c.at) >= 0 && now.Sub(c.at) < diskCacheTTL {
		return c.report
	}

	type target struct{ role, path string }
	var targets []target
	if c.o.DataDir != "" {
		targets = append(targets, target{RoleData, c.o.DataDir})
	}
	if c.o.CloneDirs != nil {
		for _, p := range c.o.CloneDirs() {
			if p != "" {
				targets = append(targets, target{RoleClones, p})
			}
		}
	}
	if c.o.DockerRoot != nil {
		if p := c.o.DockerRoot(); p != "" {
			targets = append(targets, target{RoleDocker, p})
		}
	}

	type reading struct {
		free, total int64
		dev         uint64
		err         error
	}
	read := map[string]reading{} // each path is statted once per check
	disks := []Disk{}
	byDev := map[uint64]int{}   // dev -> index in disks
	unavail := map[string]int{} // role -> index of its unavailable row
	addRole := func(i int, role string) {
		for _, r := range disks[i].Roles {
			if r == role {
				return
			}
		}
		disks[i].Roles = append(disks[i].Roles, role)
	}
	for _, t := range targets {
		r, seen := read[t.path]
		if !seen {
			r.free, r.total, r.dev, r.err = c.o.Stat(t.path)
			read[t.path] = r
		}
		if r.err == nil && r.total <= 0 {
			r.err = errors.New("filesystem reports no size") // never Classify(0, 0)
		}
		if r.err != nil {
			if _, ok := unavail[t.role]; ok {
				continue
			}
			unavail[t.role] = len(disks)
			disks = append(disks, Disk{Roles: []string{t.role}, At: now, Unavailable: "could not read free space"})
			continue
		}
		if i, ok := byDev[r.dev]; ok {
			addRole(i, t.role)
			continue
		}
		byDev[r.dev] = len(disks)
		disks = append(disks, Disk{
			Roles: []string{t.role}, TotalBytes: r.total, FreeBytes: r.free,
			Level: Classify(r.free, r.total), At: now,
		})
	}
	if c.o.VMDisk != nil {
		if d, ok := c.o.VMDisk(); ok {
			if d.Roles == nil {
				d.Roles = []string{RoleVMDisk}
			}
			disks = append(disks, d)
		}
	}

	c.at = now
	c.report = DiskReport{Schema: Schema, At: now, Disks: disks}
	return c.report
}

// Banner is the disk that deserves a banner: the worse of the data row and,
// when its reading is fresh, the vm-disk row. ok is false when neither is low
// or critical (a stale VM reading does not count, an unreadable disk has no
// level to show).
func (c *DiskChecker) Banner() (Disk, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rep := c.checkLocked()
	var worst Disk
	rank := func(l string) int {
		switch l {
		case DiskCritical:
			return 2
		case DiskLow:
			return 1
		}
		return 0
	}
	for _, d := range rep.Disks {
		if !hasRole(d, RoleData) && !hasRole(d, RoleVMDisk) {
			continue
		}
		if rank(d.Level) > rank(worst.Level) {
			worst = d
		}
	}
	worst.Roles = append([]string{}, worst.Roles...)
	return worst, rank(worst.Level) > 0
}

func hasRole(d Disk, role string) bool {
	for _, r := range d.Roles {
		if r == role {
			return true
		}
	}
	return false
}
