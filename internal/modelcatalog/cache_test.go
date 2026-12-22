package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/datacompat"
)

func cookieJarOf(t *testing.T, rawURL string) *cookiejar.Jar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(rawURL)
	jar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "secret", Path: "/"}})
	return jar
}

func writeCache(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, CacheFile), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readCacheFile(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, CacheFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPricesDue(t *testing.T) {
	ok := func(ago time.Duration) *Cache {
		return &Cache{Version: cacheVersion, Prices: Prices{CheckedAt: t0.Add(-ago), State: ClassOK, ReadAt: t0.Add(-ago), Entries: []analytics.PriceEntry{{Key: "opus-5-6"}}}}
	}
	failed := func(state string, ago time.Duration) *Cache {
		c := ok(100 * time.Hour)
		c.Prices.State, c.Prices.CheckedAt = state, t0.Add(-ago)
		return c
	}
	olderThanBuiltin := ok(time.Hour)
	olderThanBuiltin.Prices.ReadAt = analytics.BuiltinReadAt.Add(-48 * time.Hour)
	cases := []struct {
		name string
		c    *Cache
		want bool
	}{
		{"nil cache", nil, true},
		{"never checked", &Cache{Version: cacheVersion}, true},
		{"ok 23 h ago", ok(23 * time.Hour), false},
		{"ok 25 h ago", ok(25 * time.Hour), true},
		{"failed 30 min ago", failed(ClassUnreachable, 30*time.Minute), false},
		{"failed 61 min ago", failed(ClassUnreachable, 61*time.Minute), true},
		{"format_changed 30 min ago", failed(ClassFormatChanged, 30*time.Minute), false},
		{"refused 61 min ago", failed(ClassRefused, 61*time.Minute), true},
		{"off, just now", failed(ClassOff, time.Minute), true},
		{"ok but read before the built-in table", olderThanBuiltin, true},
		{"checked in the future", ok(-3 * time.Hour), true},
		{"ok with a zero CheckedAt", func() *Cache { c := ok(time.Hour); c.Prices.CheckedAt = time.Time{}; return c }(), true},
	}
	for _, tc := range cases {
		if got := PricesDue(tc.c, t0); got != tc.want {
			t.Errorf("%s: due = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCacheRoundTripAndDamage(t *testing.T) {
	dir := t.TempDir()
	es, err := analytics.ParsePricePage(pageExcerpt())
	if err != nil {
		t.Fatal(err)
	}
	want := &Cache{Version: cacheVersion, Prices: Prices{CheckedAt: t0, State: ClassOK, ReadAt: t0, Entries: es}}
	if err := SaveCache(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := loadCache(dir, t0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != cacheVersion || got.Prices.State != ClassOK || !got.Prices.CheckedAt.Equal(t0) || !got.Prices.ReadAt.Equal(t0) {
		t.Fatalf("round trip: %+v", got)
	}
	if len(got.Prices.Entries) != len(es) || got.Prices.Entries[0] != es[0] {
		t.Errorf("entries did not round trip")
	}
	if m, _ := os.ReadDir(dir); len(m) != 1 {
		t.Errorf("the save left %d files in the data dir", len(m))
	}

	t.Run("missing file", func(t *testing.T) {
		c, err := loadCache(t.TempDir(), t0)
		if err != nil || c == nil || c.Version != cacheVersion || c.Prices.State != "" || !PricesDue(c, t0) {
			t.Fatalf("%+v, %v", c, err)
		}
	})
	damaged := map[string]string{
		"garbage":         "this is not json \x00\x01",
		"over 1 MiB":      `{"version":1,"prices":{"state":"ok","pad":"` + strings.Repeat("x", 1<<20) + `"}}`,
		"version zero":    `{"version":0,"prices":{"state":"ok"}}`,
		"wrong type":      `{"version":1,"prices":"nope"}`,
		"empty file":      ``,
		"newer version":   `{"version":99,"prices":{"state":"ok"},"future":{"a":1}}`,
		"newer odd types": `{"version":99,"prices":[1,2,3]}`,
	}
	for name, content := range damaged {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			writeCache(t, d, content)
			c, err := loadCache(d, t0)
			if err == nil {
				t.Fatal("no error")
			}
			if c == nil || c.Version != cacheVersion || c.Prices.State != "" || len(c.Prices.Entries) != 0 || !PricesDue(c, t0) {
				t.Fatalf("not an empty, due cache: %+v", c)
			}
			if strings.HasPrefix(name, "newer") != errors.Is(err, datacompat.ErrNewer) {
				t.Errorf("err = %v; ErrNewer must hold for a newer file only", err)
			}
			if !errors.Is(err, datacompat.ErrNewer) && err.Error() != ErrCacheUnreadable.Error() {
				t.Errorf("a damaged file's error must be the fixed text, got %q", err)
			}
		})
	}

	t.Run("unknown state", func(t *testing.T) {
		d := t.TempDir()
		writeCache(t, d, `{"version":1,"prices":{"checkedAt":"2027-01-10T12:00:00Z","state":"dial tcp 10.0.0.1: boom","readAt":"2027-01-09T12:00:00Z"}}`)
		c, err := loadCache(d, t0)
		if err != nil {
			t.Fatal(err)
		}
		if c.Prices.State != ClassBadAnswer {
			t.Errorf("state %q, want %q", c.Prices.State, ClassBadAnswer)
		}
	})
	t.Run("a models-only class is not a prices state", func(t *testing.T) {
		d := t.TempDir()
		writeCache(t, d, `{"version":1,"prices":{"state":"no_account_token"}}`)
		c, _ := loadCache(d, t0)
		if c.Prices.State != ClassBadAnswer {
			t.Errorf("state %q", c.Prices.State)
		}
	})
	t.Run("readAt in the future", func(t *testing.T) {
		d := t.TempDir()
		future := t0.Add(48 * time.Hour).UTC().Format(time.RFC3339)
		writeCache(t, d, `{"version":1,"prices":{"checkedAt":"`+future+`","state":"ok","readAt":"`+future+`","entries":[{"key":"opus-5-6","input":4,"output":20,"cacheRead":0.2}]}}`)
		c, err := loadCache(d, t0)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Prices.Entries) != 0 || !c.Prices.ReadAt.IsZero() || !c.Prices.CheckedAt.IsZero() {
			t.Errorf("entries %d, readAt %v, checkedAt %v: all must be dropped", len(c.Prices.Entries), c.Prices.ReadAt, c.Prices.CheckedAt)
		}
		if !PricesDue(c, t0) {
			t.Error("not due")
		}
	})
	t.Run("LoadCache judges against the real clock", func(t *testing.T) {
		d := t.TempDir()
		future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
		writeCache(t, d, `{"version":1,"prices":{"checkedAt":"`+future+`","state":"ok","readAt":"`+future+`","entries":[{"key":"opus-5-6","input":4,"output":20,"cacheRead":0.2}]}}`)
		c, err := LoadCache(d)
		if err != nil || len(c.Prices.Entries) != 0 || !c.Prices.ReadAt.IsZero() {
			t.Errorf("%+v, %v", c, err)
		}
	})
	t.Run("readAt a little ahead is kept", func(t *testing.T) {
		d := t.TempDir()
		soon := t0.Add(2 * time.Hour).UTC().Format(time.RFC3339)
		writeCache(t, d, `{"version":1,"prices":{"checkedAt":"`+soon+`","state":"ok","readAt":"`+soon+`","entries":[{"key":"opus-5-6","input":4,"output":20,"cacheRead":0.2}]}}`)
		c, _ := loadCache(d, t0)
		if len(c.Prices.Entries) != 1 {
			t.Errorf("%d entries", len(c.Prices.Entries))
		}
	})
}

func TestRunIfDueOff(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	dir := t.TempDir()
	k := checkerAt(srv.URL, srv.Client())

	// A last good section is kept; only the state changes.
	prev := goodPrev(t)
	if err := SaveCache(dir, &Cache{Version: cacheVersion, Prices: prev}); err != nil {
		t.Fatal(err)
	}
	c, changed, err := RunIfDue(context.Background(), k, dir, false)
	if err != nil || !changed {
		t.Fatalf("changed %v, err %v", changed, err)
	}
	if c.Prices.State != ClassOff || !c.Prices.ReadAt.Equal(prev.ReadAt) || len(c.Prices.Entries) != len(prev.Entries) {
		t.Fatalf("returned %+v", c.Prices)
	}
	if n := srv.count.Load(); n != 0 {
		t.Fatalf("%d requests with the switch off", n)
	}
	onDisk, err := loadCache(dir, t0)
	if err != nil || onDisk.Prices.State != ClassOff || !onDisk.Prices.ReadAt.Equal(prev.ReadAt) || len(onDisk.Prices.Entries) != len(prev.Entries) {
		t.Fatalf("on disk %+v, %v", onDisk, err)
	}
	if PricesDue(onDisk, t0) != true {
		t.Error("an off section must be due as soon as the switch is on")
	}

	// Off again: nothing to write.
	if _, changed, _ := RunIfDue(context.Background(), k, dir, false); changed {
		t.Error("off over off reported a change")
	}
	if srv.count.Load() != 0 {
		t.Error("a request was made")
	}

	// Switch on: the section is due at once and is fetched.
	c, changed, err = RunIfDue(context.Background(), k, dir, true)
	if err != nil || !changed || c.Prices.State != ClassOK {
		t.Fatalf("on: state %q changed %v err %v", c.Prices.State, changed, err)
	}
	if srv.count.Load() != 1 {
		t.Errorf("%d requests, want 1", srv.count.Load())
	}
}

func TestRunIfDueNeverCheckedOffStoresOff(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	dir := t.TempDir()
	c, changed, err := RunIfDue(context.Background(), checkerAt(srv.URL, srv.Client()), dir, false)
	if err != nil || !changed || c.Prices.State != ClassOff || srv.count.Load() != 0 {
		t.Fatalf("%+v changed %v err %v requests %d", c, changed, err, srv.count.Load())
	}
	if got, _ := loadCache(dir, t0); got.Prices.State != ClassOff {
		t.Errorf("stored %q", got.Prices.State)
	}
}

func TestRunIfDueFetchesSavesAndRespectsDue(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	dir := t.TempDir()
	k := checkerAt(srv.URL, srv.Client())
	c, changed, err := RunIfDue(context.Background(), k, dir, true)
	if err != nil || !changed || c.Prices.State != ClassOK || len(c.Prices.Entries) < 8 {
		t.Fatalf("%+v changed %v err %v", c, changed, err)
	}
	if got, err := loadCache(dir, t0); err != nil || got.Prices.State != ClassOK || len(got.Prices.Entries) != len(c.Prices.Entries) {
		t.Fatalf("saved %+v, %v", got, err)
	}
	// Not due now: no second request, nothing changed.
	c2, changed, err := RunIfDue(context.Background(), k, dir, true)
	if err != nil || changed || c2.Prices.State != ClassOK || srv.count.Load() != 1 {
		t.Fatalf("second run: changed %v err %v requests %d", changed, err, srv.count.Load())
	}
	// A day later it is due again.
	k.Now = func() time.Time { return t0.Add(25 * time.Hour) }
	if _, changed, _ := RunIfDue(context.Background(), k, dir, true); !changed || srv.count.Load() != 2 {
		t.Errorf("after 25 h: changed %v requests %d", changed, srv.count.Load())
	}
}

func TestRunIfDueFailureKeepsLastGoodOnDisk(t *testing.T) {
	srv := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>portal</html>")) })
	dir := t.TempDir()
	prev := goodPrev(t)
	if err := SaveCache(dir, &Cache{Version: cacheVersion, Prices: prev}); err != nil {
		t.Fatal(err)
	}
	c, changed, err := RunIfDue(context.Background(), checkerAt(srv.URL, srv.Client()), dir, true)
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	assertKept(t, c.Prices, prev, ClassFormatChanged)
	got, _ := loadCache(dir, t0)
	assertKept(t, got.Prices, prev, ClassFormatChanged)
}

func TestRunIfDueNewerFileLeftAlone(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	dir := t.TempDir()
	const newer = `{"version":99,"prices":{"state":"ok"},"future":{"a":1}}`
	writeCache(t, dir, newer)
	c, changed, err := RunIfDue(context.Background(), checkerAt(srv.URL, srv.Client()), dir, true)
	if !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("err = %v, want ErrNewer", err)
	}
	if c == nil || c.Prices.State != ClassOK || len(c.Prices.Entries) < 8 || !changed {
		t.Fatalf("the fetch must still work in memory: %+v changed %v", c, changed)
	}
	if got := readCacheFile(t, dir); got != newer {
		t.Errorf("the newer file was rewritten: %s", got)
	}
	if m, _ := os.ReadDir(dir); len(m) != 1 {
		t.Errorf("%d files in the data dir, want only the newer one", len(m))
	}
	// Also with the switch off.
	if _, _, err := RunIfDue(context.Background(), checkerAt(srv.URL, srv.Client()), dir, false); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("off: err = %v", err)
	}
	if got := readCacheFile(t, dir); got != newer {
		t.Errorf("the newer file was rewritten when off: %s", got)
	}
}

func TestRunIfDueReplacesDamagedFile(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	dir := t.TempDir()
	writeCache(t, dir, "garbage")
	c, changed, err := RunIfDue(context.Background(), checkerAt(srv.URL, srv.Client()), dir, true)
	if err != nil || !changed || c.Prices.State != ClassOK {
		t.Fatalf("%+v changed %v err %v", c, changed, err)
	}
	if got, err := loadCache(dir, t0); err != nil || got.Prices.State != ClassOK {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestRunIfDueCancelledWritesNothing(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := RunIfDue(ctx, checkerAt(srv.URL, srv.Client()), dir, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if m, _ := os.ReadDir(dir); len(m) != 0 {
		t.Errorf("a cancelled check wrote %d files", len(m))
	}
}

// What the cache holds after a failure is a class, never the server's address
// or the Go error text.
func TestNoErrorTextStored(t *testing.T) {
	srv := newPageServer(t, servePage(nil))
	addr := strings.TrimPrefix(srv.URL, "http://")
	client := srv.Client()
	srv.Close()
	dir := t.TempDir()
	c, changed, err := RunIfDue(context.Background(), checkerAt(srv.URL, client), dir, true)
	if err != nil || !changed || c.Prices.State != ClassUnreachable {
		t.Fatalf("%+v changed %v err %v", c, changed, err)
	}
	raw := readCacheFile(t, dir)
	host, port, _ := strings.Cut(addr, ":")
	for _, banned := range []string{addr, host, port, "dial", "connect", "refused", "tcp", "Get ", "http", "127.0.0.1"} {
		if strings.Contains(raw, banned) {
			t.Errorf("the cache file contains %q: %s", banned, raw)
		}
	}
	if !strings.Contains(raw, `"state":"unreachable"`) {
		t.Errorf("cache: %s", raw)
	}
}
