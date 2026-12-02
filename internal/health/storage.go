package health

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// Storage (T2) timing, spec 4.1.
const (
	storageTimeout = 30 * time.Second // the data-folder walk
	storageMinTTL  = 60 * time.Second
	storageTTLMult = 20 // a refresh waits 20 x what the last one cost
)

// vmAskTimeout bounds the VM-state question (a variable so a test can shorten it).
var vmAskTimeout = 5 * time.Second

// Fixed reasons for docker storage that was not asked.
const (
	unavailVMStopped = "box VM stopped"
	unavailVMUnknown = "box VM state unknown"
)

// StorageOptions are the sources of a StorageCache. Nil sources are skipped.
type StorageOptions struct {
	DataDir string
	// ExtraDB lists database files kept outside DataDir (resolved paths, so
	// they compare equal to the resolved data root).
	ExtraDB   func() []string
	CloneDirs func() []string
	// Docker and DockerView are nil when docker is not used.
	Docker     Docker
	DockerView func(context.Context) (box.DaemonView, error)
	// Instance labels the box containers of this CuliBox; DockerScope is
	// ScopeCuliBox on macOS (its own VM) and ScopeMachine on Linux.
	Instance, DockerScope string
	// VM is the box VM gate on macOS; nil on Linux (no VM, always running).
	VM *VMGate
	// Measure replaces the real measurement (test seam); nil = real.
	Measure func(ctx context.Context) Storage
	Now     func() time.Time
}

// StorageCache is the T2 cache: what CuliBox stores, measured by a walk that
// runs only when somebody asks and never on the asker's time. Get returns
// what is known and starts at most one refresh when the answer is old.
type StorageCache struct {
	o StorageOptions

	mu         sync.Mutex
	have       bool
	last       Storage
	fetchedAt  time.Time
	refreshing bool
	dockerRoot string
}

// NewStorageCache returns an empty cache; a nil Now gets time.Now.
func NewStorageCache(o StorageOptions) *StorageCache {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &StorageCache{o: o}
}

// Get returns the last result, or a Measuring one before the first. It never
// waits: when the result is older than max(60 s, 20 x what its walk cost,
// docker time excluded) it starts one refresh in the background
// (single-flight). The result is a copy.
func (c *StorageCache) Get() Storage {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.o.Now()
	if !c.have {
		c.startLocked()
		return Storage{At: now, Measuring: true, Categories: []Category{}}
	}
	ttl := max(storageMinTTL, time.Duration(storageTTLMult*c.last.walkMS)*time.Millisecond)
	if age := now.Sub(c.fetchedAt); age >= ttl {
		c.startLocked()
	}
	return copyStorage(c.last)
}

// DockerRoot is docker's data folder once a measurement has learned it, else "".
func (c *StorageCache) DockerRoot() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dockerRoot
}

func (c *StorageCache) startLocked() {
	if c.refreshing {
		return
	}
	c.refreshing = true
	go c.refresh()
}

func (c *StorageCache) refresh() {
	ctx, cancel := context.WithTimeout(context.Background(), storageTimeout)
	defer cancel()
	var res Storage
	ok := false
	defer func() {
		if r := recover(); r != nil {
			log.Printf("health: storage measurement panicked: %v", r)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		now := c.o.Now()
		switch {
		case ok:
			if res.At.IsZero() {
				res.At = now
			}
			if res.Categories == nil {
				res.Categories = []Category{}
			}
			res.Measuring = false
			c.last, c.have = res, true
		case !c.have:
			// Never leave the page on "measuring" forever: say it failed.
			c.last, c.have = Storage{At: now, Partial: true, Categories: []Category{}}, true
		}
		c.fetchedAt = now // a failed refresh waits its turn too
		c.refreshing = false
	}()
	if c.o.Measure != nil {
		res = c.o.Measure(ctx)
	} else {
		res = c.measure(ctx)
	}
	ok = true
}

// measure is the real T2 measurement. The walk runs under ctx (30 s); docker
// runs at the same time under its own per-call timeouts, so a slow walk does
// not cut docker short and a slow docker does not cut the walk short.
func (c *StorageCache) measure(ctx context.Context) Storage {
	start := time.Now() // real time, for TookMS only
	at := c.o.Now()
	var ds *DockerStorage
	var wg sync.WaitGroup
	if c.o.Docker != nil {
		wg.Add(1)
		defer wg.Wait() // a panic in the walk must not leave docker running
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("health: docker storage panicked: %v", r)
					ds = &DockerStorage{At: at, Scope: c.scope(), Unavailable: unavailDockerSilent}
				}
			}()
			ds = c.measureDocker(context.WithoutCancel(ctx))
			ds.At = at
		}()
	}

	var extra, clones []string
	if c.o.ExtraDB != nil {
		extra = c.o.ExtraDB()
	}
	if c.o.CloneDirs != nil {
		clones = c.o.CloneDirs()
	}
	cats, partial := MeasureDataDir(ctx, c.o.DataDir, extra)
	cl, clPartial := MeasureClones(ctx, clones)
	cats = append(cats, cl)
	partial = partial || clPartial
	if _, err := os.Lstat(resolveRoot(c.o.DataDir)); err != nil {
		partial = true // the data folder itself could not be read: not "0 bytes"
	}
	walkMS := time.Since(start).Milliseconds() // the walk alone: docker runs beside it
	wg.Wait()

	return Storage{
		At:         at,
		TookMS:     time.Since(start).Milliseconds(),
		walkMS:     walkMS,
		Partial:    partial,
		Categories: cats,
		Docker:     ds,
	}
}

func (c *StorageCache) scope() string {
	if c.o.DockerScope == "" {
		return ScopeMachine
	}
	return c.o.DockerScope
}

// measureDocker asks docker for its sizes, never starting the box VM: on
// macOS a VM that is not known to be running is reported, not asked.
func (c *StorageCache) measureDocker(ctx context.Context) *DockerStorage {
	scope := c.scope()
	if c.o.VM != nil {
		running, known := c.askVM(ctx)
		if !running {
			reason := unavailVMUnknown
			if known {
				reason = unavailVMStopped
			}
			return &DockerStorage{Scope: scope, Unavailable: reason}
		}
	}
	// Docker's data folder is learned here (a docker call, so not by T0).
	// On macOS it is inside the VM and has no folder on this machine.
	if c.o.VM == nil && c.o.DockerView != nil && c.DockerRoot() == "" {
		if p, _ := DockerRootDir(ctx, c.o.Docker, c.o.DockerView); p != "" {
			c.mu.Lock()
			c.dockerRoot = p
			c.mu.Unlock()
		}
	}
	return MeasureDocker(ctx, c.o.Docker, c.o.Instance, scope)
}

// askVM asks the VM gate under its own short timeout. The hook may ignore its
// context, so it runs in a goroutine and a late answer is dropped: a hanging
// hook reads as "unknown" and cannot freeze the measurement.
func (c *StorageCache) askVM(ctx context.Context) (running, known bool) {
	return askVMGate(ctx, c.o.VM)
}

// askVMGate is askVM for any gate: the sampler asks it before a docker call
// about a box.
func askVMGate(ctx context.Context, g *VMGate) (running, known bool) {
	ctx, cancel := context.WithTimeout(ctx, vmAskTimeout)
	defer cancel()
	type answer struct{ running, known bool }
	ch := make(chan answer, 1)
	go func() {
		r, k := g.Running(ctx)
		ch <- answer{r, k}
	}()
	select {
	case a := <-ch:
		return a.running, a.known
	case <-ctx.Done():
		return false, false
	}
}

// copyStorage deep-copies the slices and the docker block.
func copyStorage(s Storage) Storage {
	s.Categories = append([]Category{}, s.Categories...)
	if s.Docker != nil {
		d := *s.Docker
		if d.CuliBoxImages != nil {
			v := *d.CuliBoxImages
			d.CuliBoxImages = &v
		}
		if d.BoxContainers != nil {
			v := *d.BoxContainers
			d.BoxContainers = &v
		}
		s.Docker = &d
	}
	return s
}
