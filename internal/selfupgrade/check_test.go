package selfupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var checkNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

type checkEnv struct {
	dir   string
	exe   string
	cache string
	calls atomic.Int32
	logs  []string
	mu    sync.Mutex
	c     *Checker
}

// newCheckEnv is a release Checker over a temp data dir; its lookup counts calls and
// answers rel/err.
func newCheckEnv(t *testing.T, rel Release, err error) *checkEnv {
	t.Helper()
	e := &checkEnv{dir: t.TempDir()}
	bin := t.TempDir()
	e.exe = filepath.Join(bin, "culibox")
	if werr := os.WriteFile(e.exe, []byte("x"), 0o755); werr != nil {
		t.Fatal(werr)
	}
	e.cache = filepath.Join(e.dir, "upgrade-check.json")
	e.c = &Checker{
		Current:   "v1.2.0",
		Exe:       e.exe,
		CachePath: e.cache,
		Release:   true,
		Lookup: func(context.Context) (Release, error) {
			e.calls.Add(1)
			return rel, err
		},
		Now:      func() time.Time { return checkNow },
		Interval: 24 * time.Hour,
		Logf: func(f string, a ...any) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.logs = append(e.logs, f)
		},
	}
	return e
}

func (e *checkEnv) seed(t *testing.T, tag string, age time.Duration) {
	t.Helper()
	cf := cacheFile{Latest: tag, NotesURL: releasePagePrefix + "tag/" + tag, CheckedMs: checkNow.Add(-age).UnixMilli()}
	if err := writeCache(e.cache, cf); err != nil {
		t.Fatal(err)
	}
}

func checkRelease(tag string) Release {
	return Release{Tag: tag, NotesURL: releasePagePrefix + "tag/" + tag}
}

func TestCheckerFreshCacheNoLookup(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.seed(t, "v1.3.0", time.Hour)
	wait := e.c.start(context.Background())
	if n := e.calls.Load(); n != 0 {
		t.Fatalf("lookups = %d, want 0 for a fresh cache", n)
	}
	if wait != 23*time.Hour {
		t.Errorf("next lookup in %v, want 23h", wait)
	}
	r := e.c.Report()
	if r.Latest != "v1.3.0" || !r.Newer || r.CheckedMs != checkNow.Add(-time.Hour).UnixMilli() {
		t.Errorf("Report = %+v", r)
	}
	if !r.CanUpgrade || r.Reason != "" || r.SetupLine != "" {
		t.Errorf("a writable release install should be upgradable: %+v", r)
	}
}

func TestCheckerStaleCacheLooksUpOnce(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.seed(t, "v1.3.0", 25*time.Hour)
	e.c.start(context.Background())
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1", n)
	}
	if r := e.c.Report(); r.Latest != "v1.4.0" || !r.Newer || r.CheckedMs != checkNow.UnixMilli() {
		t.Errorf("Report = %+v", r)
	}
	cf, ok := readCache(e.cache)
	if !ok || cf.Latest != "v1.4.0" || cf.CheckedMs != checkNow.UnixMilli() {
		t.Errorf("cache after lookup = %+v ok=%v", cf, ok)
	}
	fi, err := os.Stat(e.cache)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("cache mode = %v err %v, want 0600", fi.Mode().Perm(), err)
	}
	ents, _ := os.ReadDir(e.dir)
	if len(ents) != 1 {
		t.Errorf("the data dir holds %d entries, want only the cache", len(ents))
	}
}

func TestCheckerMissingCacheLooksUp(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.c.start(context.Background())
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1", n)
	}
}

func TestCheckerKeepsLastGoodOnError(t *testing.T) {
	e := newCheckEnv(t, Release{}, &Error{Kind: RateLimited, Err: errors.New("limit")})
	e.seed(t, "v1.3.0", 25*time.Hour)
	before, _ := os.ReadFile(e.cache)
	e.c.start(context.Background())
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1", n)
	}
	r := e.c.Report()
	if r.Latest != "v1.3.0" || !r.Newer {
		t.Errorf("Report lost the last good answer: %+v", r)
	}
	after, _ := os.ReadFile(e.cache)
	if string(before) != string(after) {
		t.Error("a failed lookup rewrote the cache")
	}
	e.mu.Lock()
	n := len(e.logs)
	e.mu.Unlock()
	if n != 1 {
		t.Errorf("logged %d lines, want 1", n)
	}
}

func TestCheckerErrorWithoutCacheWritesNothing(t *testing.T) {
	e := newCheckEnv(t, Release{}, &Error{Kind: Unreachable, Err: errors.New("down")})
	e.c.start(context.Background())
	if r := e.c.Report(); r.Latest != "" || r.Newer || r.CheckedMs != 0 {
		t.Errorf("Report = %+v", r)
	}
	if _, err := os.Stat(e.cache); err == nil {
		t.Error("a failed lookup wrote a cache")
	}
}

func TestCheckerNotReleaseNoLookup(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.c.Release = false
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.c.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run of a non-release did not return")
	}
	cancel()
	if n := e.calls.Load(); n != 0 {
		t.Fatalf("lookups = %d, want 0", n)
	}
	r := e.c.Report()
	if r.CanUpgrade || r.Reason != "This CuliBox was not installed from a release." || r.SetupLine != SetupLine || r.Current != "v1.2.0" {
		t.Errorf("Report = %+v", r)
	}
}

func TestCheckerSameVersionNotNewer(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.2.0"), nil)
	e.c.start(context.Background())
	r := e.c.Report()
	if r.Latest != "v1.2.0" || r.Newer {
		t.Errorf("Report = %+v, want Latest v1.2.0 and not newer", r)
	}
}

func TestCheckerUnwritableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	if err := os.Chmod(filepath.Dir(e.exe), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(e.exe), 0o755) })
	e.c.start(context.Background())
	r := e.c.Report()
	_, why := Installable(e.exe)
	if r.CanUpgrade || r.Reason != why || !strings.Contains(r.Reason, "which this user cannot write.") || r.SetupLine != SetupLine {
		t.Errorf("Report = %+v", r)
	}
	if !r.Newer || r.Latest != "v1.4.0" {
		t.Errorf("the check still reports the release: %+v", r)
	}
}

func TestInstallableLeavesNoProbe(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "culibox")
	if ok, why := Installable(exe); !ok || why != "" {
		t.Fatalf("Installable = %v %q", ok, why)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("the probe left %d files", len(ents))
	}
	ok, why := Installable(filepath.Join(dir, "missing", "culibox"))
	if ok || why != "CuliBox is installed in "+filepath.Join(dir, "missing")+", which this user cannot write." {
		t.Errorf("Installable of a missing dir = %v %q", ok, why)
	}
}

func TestCheckerCacheSymlinkIgnored(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	cf := cacheFile{Latest: "v1.3.0", CheckedMs: checkNow.Add(-time.Hour).UnixMilli()}
	if err := writeCache(target, cf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.cache); err != nil {
		t.Fatal(err)
	}
	e.c.start(context.Background())
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1: the symlinked cache was followed", n)
	}
	if r := e.c.Report(); r.Latest != "v1.4.0" {
		t.Errorf("Report = %+v", r)
	}
	// The save replaced the link and did not write through it.
	if fi, err := os.Lstat(e.cache); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("cache after lookup: %v %v", fi, err)
	}
	if got, _ := readCache(target); got.Latest != "v1.3.0" {
		t.Errorf("the link target was written: %+v", got)
	}
}

func TestCheckerCacheFIFOIgnored(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	if err := syscallMkfifo(e.cache); err != nil {
		t.Skip("no fifo:", err)
	}
	done := make(chan struct{})
	go func() { e.c.start(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO cache blocked the checker")
	}
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1", n)
	}
}

func TestCheckerTamperedCacheIgnored(t *testing.T) {
	ms := checkNow.Add(-time.Hour).UnixMilli()
	for name, body := range map[string]string{
		"bad tag":   `{"latest":"v1.3.0-evil","checked_ms":` + itoa(ms) + `}`,
		"not json":  `{`,
		"no time":   `{"latest":"v1.3.0"}`,
		"future":    `{"latest":"v1.3.0","checked_ms":` + itoa(checkNow.Add(time.Hour).UnixMilli()) + `}`,
		"too large": `{"latest":"v1.3.0","checked_ms":` + itoa(ms) + `,"pad":"` + strings.Repeat("a", maxCacheBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
			if err := os.WriteFile(e.cache, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			e.c.start(context.Background())
			if n := e.calls.Load(); n != 1 {
				t.Fatalf("lookups = %d, want 1: the cache was trusted", n)
			}
		})
	}
}

func TestCheckerTamperedNotesURLDropped(t *testing.T) {
	ms := checkNow.Add(-time.Hour).UnixMilli()
	for _, u := range []string{
		"https://evil.example/x",
		"javascript:alert(1)",
		"https://github.com/culiops/culibox/releases/../../evil",
		"https://github.com/culiops/culibox/releases/tag/v1 .3.0",
	} {
		e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
		body := `{"latest":"v1.3.0","notes_url":` + quote(u) + `,"checked_ms":` + itoa(ms) + `}`
		if err := os.WriteFile(e.cache, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		e.c.start(context.Background())
		r := e.c.Report()
		if r.Latest != "v1.3.0" || r.NotesURL != "" {
			t.Errorf("%q: Report = %+v, want the tag kept and the link dropped", u, r)
		}
	}
}

func TestCheckerLookupBadNotesURLDropped(t *testing.T) {
	rel := Release{Tag: "v1.4.0", NotesURL: "https://evil.example/"}
	e := newCheckEnv(t, rel, nil)
	e.c.start(context.Background())
	if r := e.c.Report(); r.Latest != "v1.4.0" || r.NotesURL != "" {
		t.Errorf("Report = %+v", r)
	}
}

func TestCheckerRunLooksUpAgainAfterInterval(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.c.Interval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.c.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for e.calls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if n := e.calls.Load(); n < 3 {
		t.Fatalf("lookups = %d, want at least 3", n)
	}
}

func TestCheckerReportDuringRun(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.c.Interval = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.c.Run(ctx); close(done) }()
	for i := 0; i < 200; i++ {
		_ = e.c.Report()
	}
	cancel()
	<-done
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func syscallMkfifo(path string) error { return syscall.Mkfifo(path, 0o600) }
