package health

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// lockedClock is a settable clock safe for the cache's refresh goroutine.
type lockedClock struct {
	mu sync.Mutex
	t  time.Time
}

func newLockedClock() *lockedClock { return &lockedClock{t: time.Unix(1_700_000_000, 0)} }
func (c *lockedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *lockedClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// waitFor polls cond for up to 2 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStorageNeverWaits(t *testing.T) {
	release := make(chan struct{})
	c := NewStorageCache(StorageOptions{Measure: func(ctx context.Context) Storage {
		<-release
		return Storage{TookMS: 7, Categories: []Category{{Key: "logs", Bytes: 42}}}
	}})
	start := time.Now()
	got := c.Get()
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("Get took %v, want < 50 ms", d)
	}
	if !got.Measuring {
		t.Errorf("first Get = %+v, want Measuring", got)
	}
	if got.Categories == nil {
		t.Error("Categories is nil, want an empty slice")
	}
	close(release)
	waitFor(t, "the result", func() bool { return !c.Get().Measuring })
	got = c.Get()
	if got.TookMS != 7 || len(got.Categories) != 1 || got.Categories[0].Bytes != 42 {
		t.Errorf("after release Get = %+v", got)
	}
}

func TestStorageTTL(t *testing.T) {
	for _, tc := range []struct {
		name         string
		took         int64
		noRefreshAt  time.Duration
		refreshAfter time.Duration
	}{
		{"slow walk waits 20x", 5000, 99 * time.Second, 101 * time.Second},
		{"fast walk waits 60 s", 100, 59 * time.Second, 61 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newLockedClock()
			var calls atomic.Int32
			c := NewStorageCache(StorageOptions{Now: clk.Now, Measure: func(context.Context) Storage {
				calls.Add(1)
				return Storage{TookMS: tc.took}
			}})
			c.Get()
			waitFor(t, "first result", func() bool { return !c.Get().Measuring })
			if n := calls.Load(); n != 1 {
				t.Fatalf("calls = %d after the first measure, want 1", n)
			}
			clk.Advance(tc.noRefreshAt)
			c.Get()
			time.Sleep(20 * time.Millisecond)
			if n := calls.Load(); n != 1 {
				t.Errorf("calls = %d at %v, want no refresh yet", n, tc.noRefreshAt)
			}
			clk.Advance(tc.refreshAfter - tc.noRefreshAt)
			c.Get()
			waitFor(t, "the refresh", func() bool { return calls.Load() == 2 })
		})
	}
}

func TestStorageSingleFlight(t *testing.T) {
	clk := newLockedClock()
	var calls atomic.Int32
	release := make(chan struct{})
	c := NewStorageCache(StorageOptions{Now: clk.Now, Measure: func(context.Context) Storage {
		if calls.Add(1) > 1 {
			<-release
		}
		return Storage{TookMS: 1}
	}})
	c.Get()
	waitFor(t, "first result", func() bool { return !c.Get().Measuring })
	clk.Advance(2 * time.Minute)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); c.Get() }()
	}
	wg.Wait()
	waitFor(t, "the refresh to start", func() bool { return calls.Load() >= 2 })
	time.Sleep(20 * time.Millisecond)
	if n := calls.Load(); n != 2 {
		t.Errorf("Measure calls = %d, want 2 (one first measure, one refresh)", n)
	}
	close(release)
}

func TestStorageMeasurePanicIsRecovered(t *testing.T) {
	c := NewStorageCache(StorageOptions{Measure: func(context.Context) Storage { panic("boom") }})
	c.Get()
	waitFor(t, "the failed measure to settle", func() bool { return !c.Get().Measuring })
	got := c.Get()
	if !got.Partial || got.Categories == nil {
		t.Errorf("after a panic Get = %+v, want Partial with an empty (non-nil) slice", got)
	}
}

func TestStorageTimeoutPartial(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "accounts", "a.json"), 4096)
	f := &fakeDocker{out: map[string]string{"system df": dfJSON}}
	c := NewStorageCache(StorageOptions{DataDir: root, Docker: f})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := c.measure(ctx)
	if !got.Partial {
		t.Error("a walk whose context ended must be Partial")
	}
	if got.Docker == nil || len(f.calls) == 0 {
		t.Errorf("docker has its own timeouts and must still run: docker=%v calls=%v", got.Docker, f.calls)
	}
}

func TestStorageRealMeasureShape(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "accounts", "a.json"), 4096)
	clone := t.TempDir()
	writeFile(t, filepath.Join(clone, "x"), 4096)
	c := NewStorageCache(StorageOptions{DataDir: root, CloneDirs: func() []string { return []string{clone} }})
	got := c.measure(context.Background())
	if got.Partial {
		t.Error("Partial on a small tree")
	}
	if n := len(got.Categories); n != len(CategoryKeys) {
		t.Fatalf("categories = %d, want %d", n, len(CategoryKeys))
	}
	for i, k := range CategoryKeys {
		if got.Categories[i].Key != k {
			t.Errorf("categories[%d] = %q, want %q", i, got.Categories[i].Key, k)
		}
	}
	if last := got.Categories[len(got.Categories)-1]; last.Count != 1 || last.Bytes < 4096 {
		t.Errorf("clones = %+v", last)
	}
	if got.Docker != nil {
		t.Error("Docker set without a docker source")
	}
}

func TestStorageUnreadableDataRootIsNotZero(t *testing.T) {
	c := NewStorageCache(StorageOptions{DataDir: filepath.Join(t.TempDir(), "gone")})
	got := c.measure(context.Background())
	if !got.Partial {
		t.Error("an unreadable data folder must not read as all-zero sizes")
	}
	var unreadable int
	for _, cat := range got.Categories {
		unreadable += cat.Unreadable
	}
	if unreadable == 0 {
		t.Error("the unreadable count is not carried")
	}
}

func TestStorageExtraDBCounted(t *testing.T) {
	root := t.TempDir()
	out := t.TempDir()
	db := filepath.Join(out, "analytics.db")
	writeFile(t, db, 8192)
	c := NewStorageCache(StorageOptions{DataDir: root, ExtraDB: func() []string { return []string{db} }})
	got := c.measure(context.Background())
	for _, cat := range got.Categories {
		if cat.Key == "databases" && cat.Bytes < 8192 {
			t.Errorf("databases = %d, want the extra file counted", cat.Bytes)
		}
	}
}

func TestStorageVMGate(t *testing.T) {
	for _, tc := range []struct {
		state    string
		wantCall bool
		wantWhy  string
	}{
		{"stopped", false, "box VM stopped"},
		{"", false, "box VM state unknown"},
		{"running", true, ""},
	} {
		t.Run("state "+tc.state, func(t *testing.T) {
			f := &fakeDocker{out: map[string]string{"system df": dfJSON}}
			c := NewStorageCache(StorageOptions{
				DataDir: t.TempDir(), Docker: f, DockerScope: ScopeCuliBox,
				VM: NewVMGate(func(context.Context) string { return tc.state }),
			})
			got := c.measure(context.Background())
			if got.Docker == nil {
				t.Fatal("no Docker block")
			}
			if got.Docker.Unavailable != tc.wantWhy {
				t.Errorf("Unavailable = %q, want %q", got.Docker.Unavailable, tc.wantWhy)
			}
			if (len(f.calls) > 0) != tc.wantCall {
				t.Errorf("docker calls = %q, want a call: %v", f.calls, tc.wantCall)
			}
			if got.Docker.Scope != ScopeCuliBox {
				t.Errorf("scope = %q", got.Docker.Scope)
			}
		})
	}
}

func TestStorageLearnsDockerRoot(t *testing.T) {
	dir := t.TempDir()
	f := &fakeDocker{out: map[string]string{"system df": dfJSON, "info --format": dir + "\n"}}
	c := NewStorageCache(StorageOptions{
		DataDir: t.TempDir(), Docker: f,
		DockerView: func(context.Context) (box.DaemonView, error) {
			return box.DaemonView{Endpoint: "unix:///var/run/docker.sock"}, nil
		},
	})
	if c.DockerRoot() != "" {
		t.Fatal("root known before any measure")
	}
	c.measure(context.Background())
	if c.DockerRoot() != dir {
		t.Errorf("DockerRoot = %q, want %q", c.DockerRoot(), dir)
	}
}

func TestStorageGetCopiesAreIndependent(t *testing.T) {
	c := NewStorageCache(StorageOptions{Measure: func(context.Context) Storage {
		return Storage{Categories: []Category{{Key: "logs", Bytes: 1}}, Docker: &DockerStorage{Scope: ScopeMachine}}
	}})
	c.Get()
	waitFor(t, "result", func() bool { return !c.Get().Measuring })
	a := c.Get()
	a.Categories[0].Bytes = 999
	a.Docker.Scope = "x"
	b := c.Get()
	if b.Categories[0].Bytes != 1 || b.Docker.Scope != ScopeMachine {
		t.Errorf("a caller mutated the cache: %+v", b)
	}
}
