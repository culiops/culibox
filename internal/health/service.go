package health

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/procinfo"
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
	// Procs reads the process table (procinfo.Sample). nil = the server and
	// its children are never sampled.
	Procs func() ([]procinfo.Proc, error)
	// SessionPids maps each live session id to its abduco server pid
	// (abduco.Adapter.SessionPids). nil = no sessions.
	SessionPids func() map[string]int
	// Start is when this CuliBox started (the uptime base). Zero = when the
	// Service was built.
	Start time.Time
}

// sample is one reading of the process table and what was derived from it.
// Part C extends it. Immutable once the sampler has published it.
type sample struct {
	At       time.Time
	Procs    []procinfo.Proc
	Server   *Server
	Children *Children
}

// sessionPidsLimit bounds the call to Options.SessionPids: a hung read must
// not wedge the sampler.
const sessionPidsLimit = 5 * time.Second

// Service is the health facts of this CuliBox: free space (T0) and what it
// stores (T2). Nothing runs until a method is called.
type Service struct {
	o       Options
	disks   *DiskChecker
	storage *StorageCache
	now     func() time.Time
	stat    DiskStat

	sampler  *Sampler[sample] // nil without Options.Procs
	start    time.Time
	cores    int           // the host's core count, the basis of CPU percent
	callMax  time.Duration // bound on Options.SessionPids
	pidsBusy atomic.Bool   // a SessionPids call is in flight (maybe stuck)
}

// New returns a Service. Nothing is measured until it is asked.
func New(o Options) *Service { return newService(o, nil) }

// newService is New with the sampler's clock given; nil = clockFromNow(o.Now),
// the real one. Tests inject a fake Clock here.
func newService(o Options, clk Clock) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Stat == nil {
		o.Stat = StatDisk
	}
	s := &Service{o: o, now: o.Now, stat: o.Stat, start: o.Start,
		cores: runtime.NumCPU(), callMax: sessionPidsLimit}
	if s.start.IsZero() {
		s.start = o.Now()
	}
	if o.Procs != nil {
		if clk == nil {
			clk = clockFromNow(o.Now)
		}
		s.sampler = NewSampler(s.work, clk)
	}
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

// Touch renews a reader's lease on the process sampler and starts it if it is
// not running. Only the callers that show process numbers touch it (never the
// disk report). A Service without Options.Procs has no sampler.
func (s *Service) Touch(l Lease) {
	if s.sampler != nil {
		s.sampler.Touch(l)
	}
}

// Health is the snapshot: disks, storage, and the server with its children.
// Storage and the process sample are the latest measurements (Measuring before
// the first) and never wait for a new one.
func (s *Service) Health() Snapshot {
	st := s.storage.Get()
	snap := Snapshot{
		Schema:    Schema,
		At:        s.now(),
		Measuring: st.Measuring,
		Disks:     s.disks.Check().Disks,
		Storage:   &st,
	}
	if s.sampler != nil {
		// A sample older than the slow lease is from before a pause: not current.
		if sm, at, ok := s.sampler.Latest(); ok && snap.At.Sub(at) <= slowLease {
			snap.Server, snap.Children = sm.Server, sm.Children
		} else {
			snap.Measuring = true
		}
	}
	return snap
}

// work is one sample of the process table: the server and everything it runs.
// prev is the sample before it; CPU is the change since then.
func (s *Service) work(_ context.Context, prev sample, hasPrev bool) sample {
	at := s.sampler.clk.Now()
	procs, err := s.o.Procs()
	self := os.Getpid()
	var sessions map[string]int
	sessionsOK := true
	if s.o.SessionPids != nil && err == nil {
		sessions, sessionsOK = s.sessionPids()
	}
	var prevProcs []procinfo.Proc
	var prevAt time.Time
	// A previous sample older than one slow interval plus a margin is from
	// before a pause: no CPU baseline (an hour-long average is not a rate).
	if hasPrev && at.Sub(prev.At) <= slowEvery+fastFloor {
		prevProcs, prevAt = prev.Procs, prev.At
	}
	srv, ch := serverAndChildren(procs, prevProcs, prevAt, at, self, sessions, s.start, s.o.Version, s.cores)
	if err != nil {
		tableNotRead(&srv)
		ch.Unavailable = "process table not read"
		procs = nil
	} else {
		if !sessionsOK {
			ch.Unavailable = "sessions not counted"
			ch.All.Partial = true
		}
		if srv.CPUPercent == nil && prevProcs != nil && at.Sub(prevAt) >= time.Second && inTable(procs, self) {
			// Two samples and still no rate: it will not come, so say so
			// rather than leave the page "measuring".
			if srv.Unavailable != "" {
				srv.Unavailable += "; "
			}
			srv.Unavailable += "CPU not measured"
		}
	}
	return sample{At: at, Procs: procs, Server: &srv, Children: &ch}
}

func inTable(procs []procinfo.Proc, pid int) bool {
	for _, p := range procs {
		if p.PID == pid {
			return true
		}
	}
	return false
}

// tableNotRead sets the reason of a server that could not be read, keeping
// the reason that the open files were not counted.
func tableNotRead(srv *Server) {
	srv.Unavailable = "process table not read"
	if srv.FDs == nil {
		srv.Unavailable = "open files not counted; " + srv.Unavailable
	}
}

// sessionPids runs Options.SessionPids for at most callMax. At most one call
// is ever in flight: while a previous one has not returned (it may be stuck on
// a process in uninterruptible wait), no new one starts and ok is false at
// once, so a hang costs one goroutine, not one per sample.
func (s *Service) sessionPids() (m map[string]int, ok bool) {
	if !s.pidsBusy.CompareAndSwap(false, true) {
		return nil, false
	}
	type result struct {
		m  map[string]int
		ok bool
	}
	done := make(chan result, 1)
	go func() {
		defer s.pidsBusy.Store(false)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("health: session pids panicked: %v", r)
				done <- result{} // a failed lookup, not zero sessions
			}
		}()
		done <- result{s.o.SessionPids(), true}
	}()
	t := time.NewTimer(s.callMax)
	defer t.Stop()
	select {
	case r := <-done:
		return r.m, r.ok
	case <-t.C:
		return nil, false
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
