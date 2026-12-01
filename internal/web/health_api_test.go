package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/health"
	"github.com/culiops/culibox/internal/procinfo"
)

func healthServer(svc *health.Service) *Server {
	return &Server{AllowedHosts: []string{"example.com"}, API: &API{Sessions: &mockSvc{}, Health: svc}, Terminal: http.NotFoundHandler(),
		Profiles: NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})}
}

func healthGet(t *testing.T, h http.Handler, ck *http.Cookie, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Host = "example.com"
	if ck != nil {
		r.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestHealthRoutesNeedAuth(t *testing.T) {
	s := healthServer(health.New(health.Options{DataDir: t.TempDir()}))
	ck := issueCookie(t, s)
	h := s.Handler()
	for _, p := range []string{"/api/health", "/api/health/disk"} {
		if rec := healthGet(t, h, nil, http.MethodGet, p); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without cookie = %d, want 401", p, rec.Code)
		}
		if rec := healthGet(t, h, ck, http.MethodPost, p); rec.Code == http.StatusOK || rec.Code == http.StatusNoContent {
			t.Errorf("POST %s with cookie = %d, want a refusal", p, rec.Code)
		}
		if rec := healthGet(t, h, ck, http.MethodGet, p); rec.Code != http.StatusOK {
			t.Errorf("GET %s with cookie = %d, want 200 (%s)", p, rec.Code, rec.Body)
		}
	}
}

func TestHealthRoutesMethodNotAllowed(t *testing.T) {
	a := &API{Health: health.New(health.Options{DataDir: t.TempDir()})}
	for name, fn := range map[string]http.HandlerFunc{"health": a.handleHealth, "disk": a.handleHealthDisk} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s POST = %d, want 405", name, rec.Code)
		}
	}
}

func TestHealthNilService(t *testing.T) {
	s := healthServer(nil)
	ck := issueCookie(t, s)
	h := s.Handler()
	for _, p := range []string{"/api/health", "/api/health/disk"} {
		rec := healthGet(t, h, ck, http.MethodGet, p)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "health not enabled") {
			t.Errorf("GET %s = %d %q, want 404 health not enabled", p, rec.Code, rec.Body)
		}
	}
}

type hangDocker struct{}

func (hangDocker) Stdout(ctx context.Context, _ []string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// TestHealthHandlerNeverBlocks: the storage and docker seams hang; the handler
// still answers at once with the storage marked as measuring (statfs is the
// one synchronous read, spec 4.1).
func TestHealthHandlerNeverBlocks(t *testing.T) {
	svc := health.New(health.Options{
		DataDir: t.TempDir(),
		Docker:  hangDocker{},
		DockerView: func(ctx context.Context) (box.DaemonView, error) {
			<-ctx.Done()
			return box.DaemonView{}, ctx.Err()
		},
	})
	s := healthServer(svc)
	ck := issueCookie(t, s)
	h := s.Handler()
	start := time.Now()
	rec := healthGet(t, h, ck, http.MethodGet, "/api/health")
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("GET /api/health took %v, want < 200ms", d)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d (%s)", rec.Code, rec.Body)
	}
	var got struct {
		Snapshot struct {
			Storage struct {
				Measuring bool `json:"measuring"`
			} `json:"storage"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Snapshot.Storage.Measuring {
		t.Errorf("storage.measuring = false, want true: %s", rec.Body)
	}
}

func TestHealthDiskShape(t *testing.T) {
	// A 1 GiB-free disk of 1 TiB is critical: the banner is that disk.
	stat := func(string) (int64, int64, uint64, error) { return 512 << 20, 1 << 40, 1, nil }
	s := healthServer(health.New(health.Options{DataDir: t.TempDir(), Stat: stat}))
	ck := issueCookie(t, s)
	rec := healthGet(t, s.Handler(), ck, http.MethodGet, "/api/health/disk")
	var got struct {
		Schema int              `json:"schema"`
		Disks  []map[string]any `json:"disks"`
		Banner map[string]any   `json:"banner"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != health.Schema || len(got.Disks) == 0 || got.Banner == nil || got.Banner["level"] != health.DiskCritical {
		t.Errorf("body = %s", rec.Body)
	}

	ok := func(string) (int64, int64, uint64, error) { return 500 << 30, 1 << 40, 1, nil }
	s = healthServer(health.New(health.Options{DataDir: t.TempDir(), Stat: ok}))
	ck = issueCookie(t, s)
	rec = healthGet(t, s.Handler(), ck, http.MethodGet, "/api/health/disk")
	if !strings.Contains(rec.Body.String(), `"banner":null`) {
		t.Errorf("a healthy disk must give \"banner\":null: %s", rec.Body)
	}
}

func TestHealthPathsOutsideSnapshot(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "data")
	for _, tc := range []struct{ dir, want string }{
		{data, "~/data"},
		{"/srv/x", "/srv/x"},
	} {
		s := healthServer(health.New(health.Options{DataDir: tc.dir}))
		s.API.Home = home
		ck := issueCookie(t, s)
		rec := healthGet(t, s.Handler(), ck, http.MethodGet, "/api/health")
		var got struct {
			Snapshot map[string]any    `json:"snapshot"`
			Paths    map[string]string `json:"paths"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Paths["data"] != tc.want {
			t.Errorf("paths.data = %q, want %q", got.Paths["data"], tc.want)
		}
		var walk func(v any)
		walk = func(v any) {
			switch x := v.(type) {
			case string:
				if strings.Contains(x, "/") {
					t.Errorf("snapshot has a string with '/': %q", x)
				}
			case []any:
				for _, e := range x {
					walk(e)
				}
			case map[string]any:
				for _, e := range x {
					walk(e)
				}
			}
		}
		walk(got.Snapshot)
	}
}

func TestDisplayPath(t *testing.T) {
	for _, tc := range []struct{ home, p, want string }{
		{"/home/u", "/home/u/.local/share/x", "~/.local/share/x"},
		{"/home/u", "/home/u", "~"},
		{"/home/u", "/home/user2/x", "/home/user2/x"},
		{"/home/u", "/var/lib/docker", "/var/lib/docker"},
		{"/home/u/", "/home/u/a", "~/a"},
		{"", "/srv/work", "/srv/work"},
		{"/", "/srv/work", "/srv/work"},
		{"/home/u", "", ""},
	} {
		if got := displayPath(tc.home, tc.p); got != tc.want {
			t.Errorf("displayPath(%q, %q) = %q, want %q", tc.home, tc.p, got, tc.want)
		}
	}
}

// TestVMStateCachedSharesTheEndpointCache: the health service's VM question and
// /api/vm-state are one hook call inside the 15 s cache.
func TestVMStateCachedSharesTheEndpointCache(t *testing.T) {
	var calls atomic.Int32
	a := &API{VMState: func(context.Context) string { calls.Add(1); return "running" }}
	if got := a.VMStateCached(context.Background()); got != "running" {
		t.Fatalf("VMStateCached = %q", got)
	}
	rec := httptest.NewRecorder()
	a.handleVMState(rec, httptest.NewRequest(http.MethodGet, "/api/vm-state", nil))
	if !strings.Contains(rec.Body.String(), "running") {
		t.Errorf("vm-state body = %s", rec.Body)
	}
	if got := a.VMStateCached(context.Background()); got != "running" || calls.Load() != 1 {
		t.Errorf("answer %q after %d hook calls, want one call shared", got, calls.Load())
	}
	if (&API{}).VMStateCached(context.Background()) != "" {
		t.Error("a nil VMState hook must answer \"\"")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release := make(chan struct{})
	defer close(release)
	b := &API{VMState: func(context.Context) string { <-release; return "running" }}
	if b.VMStateCached(ctx) != "" {
		t.Error("an ended ctx must answer \"\"")
	}
}

// healthProcRig is a health service whose process table counts its readings.
func healthProcRig(t *testing.T) (*Server, *http.Cookie, *atomic.Int64) {
	t.Helper()
	var reads atomic.Int64
	svc := health.New(health.Options{DataDir: t.TempDir(), Procs: func() ([]procinfo.Proc, error) {
		reads.Add(1)
		return nil, nil
	}})
	s := healthServer(svc)
	return s, issueCookie(t, s), &reads
}

func TestHealthEndpointTouchesFastLease(t *testing.T) {
	s, ck, reads := healthProcRig(t)
	h := s.Handler()
	for i := 0; i < 3; i++ {
		if rec := healthGet(t, h, ck, http.MethodGet, "/api/health"); rec.Code != http.StatusOK {
			t.Fatalf("GET /api/health = %d", rec.Code)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for reads.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("GET /api/health never started the sampler")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := reads.Load(); n != 1 {
		t.Errorf("3 GETs within a second took %d samples, want 1", n)
	}
}

func TestDiskEndpointNeverSamples(t *testing.T) {
	s, ck, reads := healthProcRig(t)
	h := s.Handler()
	for i := 0; i < 10; i++ {
		if rec := healthGet(t, h, ck, http.MethodGet, "/api/health/disk"); rec.Code != http.StatusOK {
			t.Fatalf("GET /api/health/disk = %d", rec.Code)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if n := reads.Load(); n != 0 {
		t.Errorf("GET /api/health/disk read the process table %d times", n)
	}
}
