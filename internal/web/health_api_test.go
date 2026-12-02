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

func TestResourcesRoutesNeedAuth(t *testing.T) {
	s := healthServer(health.New(health.Options{DataDir: t.TempDir()}))
	ck := issueCookie(t, s)
	h := s.Handler()
	for _, p := range []string{"/api/resources", "/api/sessions/s-1/procs"} {
		if rec := healthGet(t, h, nil, http.MethodGet, p); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without cookie = %d, want 401", p, rec.Code)
		}
	}
	if rec := healthGet(t, h, ck, http.MethodGet, "/api/resources"); rec.Code != http.StatusOK {
		t.Errorf("GET /api/resources with cookie = %d (%s)", rec.Code, rec.Body)
	}
	for _, p := range []string{"/api/resources", "/api/sessions/s-1/procs"} {
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			if rec := healthGet(t, h, ck, m, p); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d, want 405 (or the CSRF guard's 403)", m, p, rec.Code)
			}
		}
	}
}

func TestResourcesNilService(t *testing.T) {
	s := healthServer(nil)
	ck := issueCookie(t, s)
	for _, p := range []string{"/api/resources", "/api/sessions/s-1/procs"} {
		rec := healthGet(t, s.Handler(), ck, http.MethodGet, p)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "health not enabled") {
			t.Errorf("GET %s = %d %q, want 404 health not enabled", p, rec.Code, rec.Body)
		}
	}
}

// procsRig is a health service with an empty set of live sessions and a count
// of the process-table reads, which start only when something touches it.
func procsRig(t *testing.T) (*Server, *http.Cookie, *atomic.Int32) {
	t.Helper()
	var reads atomic.Int32
	svc := health.New(health.Options{
		DataDir: t.TempDir(),
		Procs: func() ([]procinfo.Proc, error) {
			reads.Add(1)
			return []procinfo.Proc{{PID: 1, Comm: "init"}}, nil
		},
		SessionPids:  func() map[string]int { return map[string]int{} },
		SessionBoxes: func() map[string]string { return map[string]string{} },
	})
	s := healthServer(svc)
	return s, issueCookie(t, s), &reads
}

func TestResourcesTouchesSlowLease(t *testing.T) {
	s, ck, reads := procsRig(t)
	time.Sleep(50 * time.Millisecond)
	if n := reads.Load(); n != 0 {
		t.Fatalf("process table read %d times before anyone asked", n)
	}
	rec := healthGet(t, s.Handler(), ck, http.MethodGet, "/api/resources")
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d (%s)", rec.Code, rec.Body)
	}
	var got struct {
		Schema    int   `json:"schema"`
		Measuring bool  `json:"measuring"`
		Sessions  []any `json:"sessions"`
		Boxes     []any `json:"boxes"`
		BoxTop    []any `json:"box_top"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != health.Schema || got.Sessions == nil || got.Boxes == nil || got.BoxTop == nil {
		t.Errorf("body = %s, want schema and three arrays (never null)", rec.Body)
	}
	deadline := time.Now().Add(2 * time.Second)
	for reads.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("GET /api/resources did not start the sampler (slow lease)")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestProcsUnknownSession404(t *testing.T) {
	s, ck, _ := procsRig(t)
	h := s.Handler()
	// The first call may answer "measuring" (nothing sampled yet); once a
	// sample knows the live sessions, an id that is not one is a 404.
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec := healthGet(t, h, ck, http.MethodGet, "/api/sessions/x/procs")
		if rec.Code == http.StatusNotFound {
			if !strings.Contains(rec.Body.String(), "unknown session") {
				t.Errorf("body = %q", rec.Body)
			}
			return
		}
		if rec.Code != http.StatusOK || time.Now().After(deadline) {
			t.Fatalf("GET procs of an unknown session = %d (%s), want 404", rec.Code, rec.Body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A bad id is refused before the service is asked: it must not renew a watch
// or start the sampler.
func TestProcsBadIDNeverTouchesService(t *testing.T) {
	s, ck, reads := procsRig(t)
	h := s.Handler()
	for _, id := range []string{"..", ".", "a%2Fb", "a%20b", "x;y", strings.Repeat("a", 81), "%C3%A9", "a%00b", "%2e%2e"} {
		rec := healthGet(t, h, ck, http.MethodGet, "/api/sessions/"+id+"/procs")
		// "." and ".." are cleaned away by the mux (a redirect) before any handler.
		if rec.Code != http.StatusNotFound && !(rec.Code == http.StatusTemporaryRedirect && strings.HasPrefix(id, ".")) {
			t.Errorf("GET procs of %q = %d, want 404", id, rec.Code)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := reads.Load(); n != 0 {
		t.Errorf("a bad id started the sampler (%d reads)", n)
	}
}

type hangBoxes struct{}

func (hangBoxes) ReadBoxes(ctx context.Context, _ []health.BoxRef) (map[string]health.BoxRead, *health.VMRead, error) {
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

// inspectDocker answers `docker inspect` and hangs on everything else.
type inspectDocker struct{}

func (inspectDocker) Stdout(ctx context.Context, args []string) (string, error) {
	if args[0] == "inspect" {
		return "/ab-box-a1 " + strings.Repeat("a", 64) + " 4000\n", nil
	}
	<-ctx.Done()
	return "", ctx.Err()
}

// TestProcsNeverBlocks: the box reader and docker top hang; the answer is at
// once, with "measuring".
func TestProcsNeverBlocks(t *testing.T) {
	svc := health.New(health.Options{
		DataDir:      t.TempDir(),
		Docker:       inspectDocker{},
		Boxes:        hangBoxes{},
		Procs:        func() ([]procinfo.Proc, error) { return []procinfo.Proc{{PID: 1, Comm: "init"}}, nil },
		SessionPids:  func() map[string]int { return map[string]int{"s-1": 900} },
		SessionBoxes: func() map[string]string { return map[string]string{"s-1": "ab-box-a1"} },
	})
	s := healthServer(svc)
	ck := issueCookie(t, s)
	h := s.Handler()
	for i := 0; i < 3; i++ {
		start := time.Now()
		rec := healthGet(t, h, ck, http.MethodGet, "/api/sessions/s-1/procs")
		if d := time.Since(start); d > 200*time.Millisecond {
			t.Fatalf("call %d took %v, want < 200ms", i, d)
		}
		var got struct {
			ID        string `json:"id"`
			Measuring bool   `json:"measuring"`
			Procs     []any  `json:"procs"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !got.Measuring || got.Procs == nil {
			t.Fatalf("call %d = %d %s, want 200 measuring", i, rec.Code, rec.Body)
		}
		time.Sleep(30 * time.Millisecond)
	}
	start := time.Now()
	healthGet(t, h, ck, http.MethodGet, "/api/resources")
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("GET /api/resources took %v, want < 200ms", d)
	}
}
