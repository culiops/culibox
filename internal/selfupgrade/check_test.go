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
	clock atomic.Int64 // the fake wall clock, Unix ns
	c     *Checker
}

func (e *checkEnv) advance(d time.Duration) { e.clock.Add(int64(d)) }

// newCheckEnv is a release Checker over a temp data dir; its lookup counts calls and
// answers rel/err.
func newCheckEnv(t *testing.T, rel Release, err error) *checkEnv {
	t.Helper()
	e := &checkEnv{dir: t.TempDir()}
	e.clock.Store(checkNow.UnixNano())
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
		Now:      func() time.Time { return time.Unix(0, e.clock.Load()) },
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
	wait := e.c.step(context.Background())
	if n := e.calls.Load(); n != 0 {
		t.Fatalf("lookups = %d, want 0 for a fresh cache", n)
	}
	if wait != time.Hour {
		t.Errorf("sleep = %v, want 1h: the longest sleep is Retry", wait)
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
	e.c.step(context.Background())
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
	e.c.step(context.Background())
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d, want 1", n)
	}
}

func TestCheckerKeepsLastGoodOnError(t *testing.T) {
	e := newCheckEnv(t, Release{}, &Error{Kind: RateLimited, Err: errors.New("limit")})
	e.seed(t, "v1.3.0", 25*time.Hour)
	before, _ := os.ReadFile(e.cache)
	e.c.step(context.Background())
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
	e.c.step(context.Background())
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
	e.c.step(context.Background())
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
	e.c.step(context.Background())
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
	e.c.step(context.Background())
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
	go func() { e.c.step(context.Background()); close(done) }()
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
			e.c.step(context.Background())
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
		e.c.step(context.Background())
		r := e.c.Report()
		if r.Latest != "v1.3.0" || r.NotesURL != "" {
			t.Errorf("%q: Report = %+v, want the tag kept and the link dropped", u, r)
		}
	}
}

func TestCheckerLookupBadNotesURLDropped(t *testing.T) {
	rel := Release{Tag: "v1.4.0", NotesURL: "https://evil.example/"}
	e := newCheckEnv(t, rel, nil)
	e.c.step(context.Background())
	if r := e.c.Report(); r.Latest != "v1.4.0" || r.NotesURL != "" {
		t.Errorf("Report = %+v", r)
	}
}

func TestCheckerFailedFirstLookupRetriedAfterRetry(t *testing.T) {
	e := newCheckEnv(t, Release{}, &Error{Kind: Unreachable, Err: errors.New("down")})
	ctx := context.Background()
	if d := e.c.step(ctx); e.calls.Load() != 1 || d != time.Hour {
		t.Fatalf("first step: lookups %d, sleep %v, want 1 and 1h", e.calls.Load(), d)
	}
	e.advance(time.Hour - time.Second)
	if d := e.c.step(ctx); e.calls.Load() != 1 || d != time.Second {
		t.Fatalf("just before Retry: lookups %d, sleep %v, want 1 and 1s", e.calls.Load(), d)
	}
	e.advance(time.Second)
	e.c.step(ctx)
	if n := e.calls.Load(); n != 2 {
		t.Fatalf("at Retry: lookups = %d, want 2", n)
	}
	if _, err := os.Stat(e.cache); err == nil {
		t.Error("a failed lookup wrote the cache; the failure time must stay in memory")
	}
}

func TestCheckerRetrySetByField(t *testing.T) {
	e := newCheckEnv(t, Release{}, &Error{Kind: Unreachable, Err: errors.New("down")})
	e.c.Retry = 10 * time.Minute
	ctx := context.Background()
	e.c.step(ctx)
	e.advance(10*time.Minute - time.Second)
	e.c.step(ctx)
	e.advance(time.Second)
	e.c.step(ctx)
	if n := e.calls.Load(); n != 2 {
		t.Fatalf("lookups = %d, want 2", n)
	}
}

func TestCheckerDailyScheduleByWallClock(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.seed(t, "v1.3.0", 23*time.Hour)
	ctx := context.Background()
	if d := e.c.step(ctx); e.calls.Load() != 0 || d != time.Hour {
		t.Fatalf("start with a 23 h cache: lookups %d, sleep %v, want 0 and 1h", e.calls.Load(), d)
	}
	e.advance(59 * time.Minute) // a sleep that overran Retry is still not 24 h
	e.c.step(ctx)
	if n := e.calls.Load(); n != 0 {
		t.Fatalf("lookups = %d at 23h59m, want 0", n)
	}
	e.advance(time.Minute) // 24 h past checked_ms
	e.c.step(ctx)
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d at 24h, want 1", n)
	}
	if r := e.c.Report(); r.Latest != "v1.4.0" {
		t.Errorf("Report = %+v", r)
	}
	// A wake after a good lookup waits a day again, not Retry.
	e.advance(2 * time.Hour)
	e.c.step(ctx)
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d 2h after a good lookup, want 1", n)
	}
}

func TestCheckerLongSleepDoesNotStretchTheSchedule(t *testing.T) {
	// A laptop sleeps for 3 days: the first wake after it looks up.
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.seed(t, "v1.3.0", time.Hour)
	ctx := context.Background()
	e.c.step(ctx)
	e.advance(72 * time.Hour)
	e.c.step(ctx)
	if n := e.calls.Load(); n != 1 {
		t.Fatalf("lookups = %d after a 3 day sleep, want 1", n)
	}
}

func TestCheckerCancelledLookupIsQuiet(t *testing.T) {
	e := newCheckEnv(t, Release{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	e.c.Lookup = func(ctx context.Context) (Release, error) {
		e.calls.Add(1)
		cancel()
		return Release{}, &Error{Kind: Unreachable, Err: ctx.Err()}
	}
	e.c.step(ctx)
	e.mu.Lock()
	n := len(e.logs)
	e.mu.Unlock()
	if n != 0 {
		t.Errorf("a cancelled lookup logged %d lines, want 0", n)
	}
}

func TestCheckerRunSleepsAtMostRetryAndLooksUpOncePerDay(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	var mu sync.Mutex
	var slept []time.Duration
	ctx, cancel := context.WithCancel(context.Background())
	e.c.after = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		slept = append(slept, d)
		n := len(slept)
		mu.Unlock()
		e.advance(d)
		if n >= 50 { // a bit over two days of wall clock
			cancel()
		}
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	done := make(chan struct{})
	go func() { e.c.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, d := range slept {
		if d <= 0 || d > time.Hour {
			t.Fatalf("slept %v, want 0 < d <= Retry", d)
		}
	}
	if n := e.calls.Load(); n != 3 {
		t.Errorf("lookups = %d in about 50 h, want 3 (at 0, 24 and 48 h)", n)
	}
}

func TestCheckerReportDuringRun(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.4.0"), nil)
	e.c.Retry = time.Millisecond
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

// TestCheckerObserveUpdatesReportAndCache: a release the installer's own fresh
// lookup found replaces the report's answer and the cache, as a good lookup does,
// so a Stale refusal does not leave the banner on an older offer.
func TestCheckerObserveUpdatesReportAndCache(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.3.0"), nil)
	e.seed(t, "v1.3.0", time.Hour)
	if r := e.c.Report(); r.Latest != "v1.3.0" {
		t.Fatalf("seeded Report = %+v", r)
	}
	e.advance(time.Minute)
	e.c.Observe(checkRelease("v1.4.0"))
	r := e.c.Report()
	if r.Latest != "v1.4.0" || r.NotesURL != releasePagePrefix+"tag/v1.4.0" || !r.Newer || r.CheckedMs != checkNow.Add(time.Minute).UnixMilli() {
		t.Fatalf("Report after Observe = %+v", r)
	}
	cf, ok := readCache(e.cache)
	if !ok || cf.Latest != "v1.4.0" || cf.NotesURL != releasePagePrefix+"tag/v1.4.0" || cf.CheckedMs != r.CheckedMs {
		t.Fatalf("cache after Observe = %+v, %v", cf, ok)
	}
	fi, err := os.Stat(e.cache)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("cache mode = %v, %v", fi, err)
	}
	if n := e.calls.Load(); n != 0 {
		t.Fatalf("Observe looked up %d times", n)
	}
	// A good answer also counts for the schedule: the next lookup is a day later.
	if w := e.c.untilDue(); w != 24*time.Hour {
		t.Fatalf("untilDue after Observe = %v", w)
	}
	ents, _ := os.ReadDir(e.dir)
	if len(ents) != 1 {
		t.Fatalf("data dir holds %v, want the cache alone", ents)
	}
}

// TestCheckerObserveIgnoresInvalid: Observe applies the lookup's checks: a tag that
// is not vX.Y.Z changes nothing, a notes URL off the release pages is dropped.
func TestCheckerObserveIgnoresInvalid(t *testing.T) {
	e := newCheckEnv(t, checkRelease("v1.3.0"), nil)
	e.seed(t, "v1.3.0", time.Hour)
	before, _ := os.ReadFile(e.cache)
	for _, tag := range []string{"", "v1.4.0-rc1", "v1.4.0\n", "main", "v01.4.0"} {
		e.c.Observe(Release{Tag: tag, NotesURL: releasePagePrefix + "tag/" + tag})
	}
	if r := e.c.Report(); r.Latest != "v1.3.0" || r.NotesURL != releasePagePrefix+"tag/v1.3.0" {
		t.Fatalf("Report after invalid Observe = %+v", r)
	}
	if after, _ := os.ReadFile(e.cache); string(after) != string(before) {
		t.Fatalf("an invalid Observe rewrote the cache: %s", after)
	}
	e.c.Observe(Release{Tag: "v1.4.0", NotesURL: "https://evil.example/x"})
	if r := e.c.Report(); r.Latest != "v1.4.0" || r.NotesURL != "" {
		t.Fatalf("Report after a foreign notes URL = %+v", r)
	}
	if cf, ok := readCache(e.cache); !ok || cf.Latest != "v1.4.0" || cf.NotesURL != "" {
		t.Fatalf("cache = %+v, %v", cf, ok)
	}
}

// TestCheckerObserveNilAndNotRelease: a nil checker (update_check off) and a
// checker of a build that is not a release do nothing.
func TestCheckerObserveNilAndNotRelease(t *testing.T) {
	var nc *Checker
	nc.Observe(checkRelease("v1.4.0")) // must not panic
	e := newCheckEnv(t, checkRelease("v1.3.0"), nil)
	e.c.Release = false
	e.c.Observe(checkRelease("v1.4.0"))
	if _, err := os.Stat(e.cache); err == nil {
		t.Fatal("a checker that is not a release build wrote a cache")
	}
}

// TestWriteCacheMode: the cache is 0600 with no chmod of its own (CreateTemp's
// mode), whatever the umask.
func TestWriteCacheMode(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	p := filepath.Join(t.TempDir(), "upgrade-check.json")
	if err := writeCache(p, cacheFile{Latest: "v1.0.0", CheckedMs: 1}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", fi.Mode(), err)
	}
}
