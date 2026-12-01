package health

import (
	"context"
	"path/filepath"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// Options are the sources of a Service.
type Options struct {
	DataDir string
	// Version is carried for later parts (the version line of the snapshot).
	Version  string
	Instance string
	// AnalyticsDB is analytics.db_path ("" = the default place, inside DataDir).
	AnalyticsDB string
	Darwin      bool
	CloneDirs   func() []string
	Docker      Docker
	DockerView  func(context.Context) (box.DaemonView, error)
	// VMState is the web API's cached vm-state answer ("running", "stopped",
	// ""). Used on macOS only.
	VMState func(context.Context) string
	// VMDisk is the free space inside the box VM (macOS) and whether it is
	// fresh. It must not block and must not lock: the disk checker calls it
	// while holding its own mutex. nil = no vm-disk row.
	VMDisk func() (Disk, bool)
	Stat   DiskStat
	// Now is the one time seam of the health package.
	Now func() time.Time
}

// Service is the health facts of this CuliBox: free space (T0) and what it
// stores (T2). Nothing runs until a method is called.
type Service struct {
	o       Options
	disks   *DiskChecker
	storage *StorageCache
	now     func() time.Time
	stat    DiskStat
}

// New returns a Service. Nothing is measured until it is asked.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Stat == nil {
		o.Stat = StatDisk
	}
	s := &Service{o: o, now: o.Now, stat: o.Stat}
	so := StorageOptions{
		DataDir:     o.DataDir,
		ExtraDB:     s.extraDB,
		CloneDirs:   o.CloneDirs,
		Docker:      o.Docker,
		DockerView:  o.DockerView,
		Instance:    o.Instance,
		DockerScope: ScopeMachine,
		Now:         o.Now,
	}
	if o.Darwin {
		so.DockerScope = ScopeCuliBox
		so.VM = NewVMGate(o.VMState)
	}
	s.storage = NewStorageCache(so)
	s.disks = NewDiskChecker(DiskOptions{
		DataDir:    o.DataDir,
		CloneDirs:  o.CloneDirs,
		DockerRoot: s.storage.DockerRoot,
		VMDisk:     o.VMDisk,
		Stat:       o.Stat,
		Now:        o.Now,
	})
	return s
}

// extraDB lists the analytics database files when they live outside the data
// folder: the file and its -wal and -shm, with the folder resolved the way the
// data root is, so they compare equal to it.
func (s *Service) extraDB() []string {
	p := s.o.AnalyticsDB
	if p == "" {
		return nil
	}
	p = filepath.Join(resolveRoot(filepath.Dir(filepath.Clean(p))), filepath.Base(p))
	return []string{p, p + "-wal", p + "-shm"}
}

// Disk is the T0 report: statfs only, cached for 30 s.
func (s *Service) Disk() DiskReport { return s.disks.Check() }

// Banner is the disk that deserves a banner, if any.
func (s *Service) Banner() (Disk, bool) { return s.disks.Banner() }

// Health is the snapshot: disks and storage. Storage is the last measurement
// (Measuring before the first) and never waits for a new one.
func (s *Service) Health() Snapshot {
	st := s.storage.Get()
	return Snapshot{
		Schema:    Schema,
		At:        s.now(),
		Measuring: st.Measuring,
		Disks:     s.disks.Check().Disks,
		Storage:   &st,
	}
}

// Paths are the raw absolute folders the page may show: "data", "docker" once
// known, and "clones" (the parent of the first clone folder that is not on
// the data folder's filesystem). The caller shortens them for display; they
// never enter a Snapshot.
func (s *Service) Paths() map[string]string {
	out := map[string]string{}
	if s.o.DataDir != "" {
		out["data"] = absPath(s.o.DataDir)
	}
	if p := s.storage.DockerRoot(); p != "" {
		out["docker"] = p
	}
	if s.o.CloneDirs != nil && s.o.DataDir != "" {
		if _, _, dataDev, err := s.stat(s.o.DataDir); err == nil {
			for _, d := range s.o.CloneDirs() {
				if d == "" {
					continue
				}
				if _, _, dev, err := s.stat(d); err == nil && dev != dataDev {
					out["clones"] = filepath.Dir(absPath(d))
					break
				}
			}
		}
	}
	return out
}

func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}
