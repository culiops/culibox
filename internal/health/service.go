package health

import (
	"context"
	"errors"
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
	// while holding its own mutex. nil = no vm-disk row, except on macOS,
	// where the Service reads it from the sampler's latest VM.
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
	// SessionBoxes maps each live session id to its box name, "" for a host
	// session (session.Manager.LiveSessionBoxes). nil = every session from
	// SessionPids is a host session.
	SessionBoxes func() map[string]string
	// Boxes reads the cgroups of the boxes of live sessions (LinuxCgroups, or
	// VMCgroups on macOS). nil, or a nil Docker: box numbers are not read.
	Boxes BoxReader
	// Cores is the host's core count, the basis of a CPU percent of the host.
	// 0 = runtime.NumCPU().
	Cores int
}

// sample is one reading of the process table and what was derived from it.
// Immutable once the sampler has published it.
type sample struct {
	At       time.Time
	Procs    []procinfo.Proc
	Server   *Server
	Children *Children
	Host     *Host
	VM       *VM
	Boxes    []Box
	Sessions []SessionUsage
	BoxTop   []BoxTop

	idx *procIndex // Procs by pid and parent, built once
	// hostPrev is the last good host tick reading (never a zero one) and
	// when it was taken: the base of the next host CPU percent.
	hostPrev   *hostRaw
	hostPrevAt time.Time
	boxPrev    map[string]boxPrev  // by box name
	tops       map[string]topPrev  // last docker top list, by box name
	boxOf      map[string]string   // live session id -> box name ("" = host)
	known      bool                // boxOf is the full live set (Procs may answer "unknown")
	lists      map[string]ProcList // watched sessions' lists, by session id
	// unknownRuns counts the samples in a row in which the live session set
	// could not be read (0 when it was).
	unknownRuns int
	vmCores     int // the box VM's cores when it answered (macOS), else 0
}

// callLimit bounds each outside call of a sample (SessionPids, SessionBoxes,
// docker inspect and top, the box reader): a hung one must not wedge the
// sampler. Spec 4.1: docker 5 s, colima ssh 5 s.
const callLimit = 5 * time.Second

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
	callMax  time.Duration // bound on each outside call of a sample
	readHost func([]procinfo.Proc, map[int]float64, *hostRaw) (Host, hostRaw)
	watches  watchSet
	// vmGate is the box VM's state on macOS (nil on Linux: no VM, always
	// running): the sampler asks it before any docker call about a box.
	vmGate *VMGate

	// One flight per kind of outside call: while one is stuck, no second
	// starts. topBusy is touched only by the sampler's goroutine.
	pidsBusy, boxesBusy, inspectBusy, readBusy flight
	topBusy                                    map[topKey]*flight

	// vmDisk is the free space inside the box VM from the latest sample that
	// read the VM (macOS), nil when it gave no disk numbers. It is read by the
	// disk checker under its mutex, so it is a stored value, not a call.
	vmDisk atomic.Pointer[Disk]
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
		cores: o.Cores, callMax: callLimit, readHost: readHost}
	if s.cores <= 0 {
		s.cores = runtime.NumCPU()
	}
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
		s.vmGate = so.VM
	}
	s.storage = NewStorageCache(so)
	vmDisk := o.VMDisk
	if vmDisk == nil && o.Darwin {
		vmDisk = s.latestVMDisk
	}
	s.disks = NewDiskChecker(DiskOptions{
		DataDir:    o.DataDir,
		CloneDirs:  o.CloneDirs,
		DockerRoot: s.storage.DockerRoot,
		VMDisk:     vmDisk,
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

// Health is the snapshot: disks, storage, the server with its children, the
// host, the box VM, the boxes and the sessions. Storage and the process sample
// are the latest measurements (Measuring before the first) and never wait for
// a new one.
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
			snap.Host, snap.VM, snap.Boxes, snap.Sessions = sm.Host, sm.VM, sm.Boxes, sm.Sessions
		} else {
			snap.Measuring = true
		}
	}
	return snap
}

// work is one sample: the process table (the server and everything it runs,
// the host sessions), the host, and the boxes of live sessions. prev is the
// sample before it; CPU is the change since then.
func (s *Service) work(_ context.Context, prev sample, hasPrev bool) sample {
	at := s.sampler.clk.Now()
	procs, err := s.o.Procs()
	if err != nil {
		procs = nil
	}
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
	if hasPrev && at.Sub(prev.At) <= baseMaxAge {
		prevProcs, prevAt = prev.Procs, prev.At
	}
	idx := newProcIndex(procs)
	pct := CPUPercents(prevProcs, procs, prevAt, at)
	srv, ch := serverAndChildren(idx, pct, at, self, sessions, s.start, s.o.Version, s.cores)
	if err != nil {
		tableNotRead(&srv)
		ch.Unavailable = "process table not read"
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
	out := sample{At: at, Procs: procs, Server: &srv, Children: &ch, idx: idx}
	s.sampleHost(&out, prev, procs, pct)
	s.sampleSessions(&out, prev, pct, err == nil, sessions, sessionsOK)
	out.idx = nil // only this sample's walks need it
	s.noteVMDisk(out.VM)
	return out
}

// vmDiskFresh is how old a VM disk reading may be and still make a vm-disk row.
const vmDiskFresh = 5 * time.Minute

// noteVMDisk keeps the VM's disk numbers of a sample that read the VM (macOS);
// a sample that did not read it leaves the last one to age out.
func (s *Service) noteVMDisk(vm *VM) {
	if !s.o.Darwin || vm == nil {
		return
	}
	if vm.Unavailable != "" || vm.DiskUnavailable != "" || vm.DiskTotal <= 0 {
		s.vmDisk.Store(nil)
		return
	}
	s.vmDisk.Store(&Disk{
		Roles: []string{RoleVMDisk}, TotalBytes: vm.DiskTotal, FreeBytes: vm.DiskFree,
		Level: Classify(vm.DiskFree, vm.DiskTotal), At: vm.At,
	})
}

// latestVMDisk is Options.VMDisk on macOS: no lock, no call.
func (s *Service) latestVMDisk() (Disk, bool) {
	d := s.vmDisk.Load()
	if d == nil || s.now().Sub(d.At) >= vmDiskFresh {
		return Disk{}, false
	}
	return *d, true
}

// sampleHost reads the host totals. Only a good tick reading becomes the next
// base: a failed read keeps the previous one (or none), never a zero.
func (s *Service) sampleHost(out *sample, prev sample, procs []procinfo.Proc, pct map[int]float64) {
	var base *hostRaw
	if prev.hostPrev != nil && out.At.Sub(prev.hostPrevAt) <= baseMaxAge {
		base = prev.hostPrev
	}
	h, raw := s.readHost(procs, pct, base)
	h.At = out.At
	out.Host = &h
	if raw != (hostRaw{}) {
		out.hostPrev, out.hostPrevAt = &raw, out.At
	} else if base != nil {
		out.hostPrev, out.hostPrevAt = base, prev.hostPrevAt
	}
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

// sessionPids runs Options.SessionPids, bounded (see bounded).
func (s *Service) sessionPids() (map[string]int, bool) {
	m, err := bounded(&s.pidsBusy, "session pids", s.callMax, func(context.Context) (map[string]int, error) {
		return s.o.SessionPids(), nil
	})
	return m, err == nil
}

// flight marks one kind of outside call as in flight (maybe stuck).
type flight struct{ atomic.Bool }

var (
	errBusy  = errors.New("the previous call has not returned")
	errLate  = errors.New("the call took too long")
	errPanic = errors.New("the call panicked")
)

// bounded runs fn with a context that ends after limit and waits at most
// limit for it. At most one call per flight is ever in flight: while a
// previous one has not returned (it may be stuck on a process in
// uninterruptible wait, or a docker that ignores its context), no new one
// starts and errBusy comes back at once, so a hang costs one goroutine, not
// one per sample. A panic in fn is an error, logged with name.
func bounded[T any](f *flight, name string, limit time.Duration, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if !f.CompareAndSwap(false, true) {
		return zero, errBusy
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	go func() {
		r := result{err: errPanic}
		// The flight is left before the result is handed over: a caller that
		// has its answer can start the next call at once.
		defer func() {
			cancel()
			f.Store(false)
			done <- r
		}()
		defer func() {
			if p := recover(); p != nil {
				log.Printf("health: %s panicked: %v", name, p)
			}
		}()
		r.v, r.err = fn(ctx)
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case r := <-done:
		return r.v, r.err
	case <-t.C:
		return zero, errLate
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
