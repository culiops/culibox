package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/modelcatalog"
)

// catalogPage is a short excerpt in the pricing page's format that the parser accepts.
func catalogPage() []byte {
	const header = "| Model | Base input tokens | 5m cache writes | 1h cache writes | Cache hits and refreshes | Output tokens |\n" +
		"| :---- | :---- | :---- | :---- | :---- | :---- |\n"
	rows := []string{
		"| Claude Fable 5.2 | $8 / MTok | $10 / MTok | $16 / MTok | $0.20 / MTok | $40 / MTok |",
		"| Claude Mythos 5.2 | $8 / MTok | $10 / MTok | $16 / MTok | $0.20 / MTok | $40 / MTok |",
		"| Claude Opus 5.6 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |",
		"| Claude Opus 5.5 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |",
		"| Claude Opus 4.1 | $15 / MTok | $18.75 / MTok | $30 / MTok | $1.50 / MTok | $75 / MTok |",
		"| Claude Sonnet 5.5 | $2 / MTok | $2.50 / MTok | $4 / MTok | $0.10 / MTok | $10 / MTok |",
		"| Claude Sonnet 5 | $2 / MTok | $2.50 / MTok | $4 / MTok | $0.20 / MTok | $10 / MTok |",
		"| Claude Sonnet 4.6 | $3 / MTok | $3.75 / MTok | $6 / MTok | $0.30 / MTok | $15 / MTok |",
		"| Claude Haiku 5.5 | $1 / MTok | $1.25 / MTok | $2 / MTok | $0.10 / MTok | $5 / MTok |",
		"| Claude Haiku 4.5 | $1 / MTok | $1.25 / MTok | $2 / MTok | $0.10 / MTok | $5 / MTok |",
	}
	return []byte("# Pricing\n\n## Model pricing\n\n" + header + strings.Join(rows, "\n") + "\n\nThe end.\n")
}

type catalogLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *catalogLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, format+" "+fmtArgs(args))
}

func (l *catalogLog) n() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.lines)
}

func useBuiltinAfter(t *testing.T) {
	t.Helper()
	analytics.UseBuiltinPrices()
	t.Cleanup(analytics.UseBuiltinPrices)
}

func goodCatalogCache(t *testing.T) *modelcatalog.Cache {
	t.Helper()
	es, err := analytics.ParsePricePage(catalogPage())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	return &modelcatalog.Cache{Version: 1, Prices: modelcatalog.Prices{CheckedAt: now, State: modelcatalog.ClassOK, ReadAt: now, Entries: es}}
}

func TestApplyCatalogPrices(t *testing.T) {
	t.Run("a good section is used", func(t *testing.T) {
		useBuiltinAfter(t)
		var l catalogLog
		applyCatalogPrices(goodCatalogCache(t), l.logf)
		if got := analytics.PricingNow().Source; got != "page" {
			t.Fatalf("Source = %q, want page", got)
		}
		if l.n() != 0 {
			t.Fatalf("logged %v", l.lines)
		}
	})
	t.Run("a failed check keeps the last good table in use", func(t *testing.T) {
		useBuiltinAfter(t)
		c := goodCatalogCache(t)
		c.Prices.State = modelcatalog.ClassUnreachable
		applyCatalogPrices(c, func(string, ...any) {})
		if got := analytics.PricingNow().Source; got != "page" {
			t.Fatalf("Source = %q, want page", got)
		}
	})
	t.Run("off keeps the last good table in use", func(t *testing.T) {
		useBuiltinAfter(t)
		c := goodCatalogCache(t)
		c.Prices.State = modelcatalog.ClassOff
		applyCatalogPrices(c, func(string, ...any) {})
		if got := analytics.PricingNow().Source; got != "page" {
			t.Fatalf("Source = %q, want page", got)
		}
	})
	t.Run("an empty cache leaves the built-in table", func(t *testing.T) {
		useBuiltinAfter(t)
		var l catalogLog
		applyCatalogPrices(&modelcatalog.Cache{Version: 1}, l.logf)
		applyCatalogPrices(nil, l.logf)
		if got := analytics.PricingNow().Source; got != "builtin" {
			t.Fatalf("Source = %q, want builtin", got)
		}
		if l.n() != 0 {
			t.Fatalf("logged %v", l.lines)
		}
	})
	t.Run("a table older than the built-in one is not used and not an error", func(t *testing.T) {
		useBuiltinAfter(t)
		c := goodCatalogCache(t)
		c.Prices.ReadAt = analytics.BuiltinReadAt.Add(-48 * time.Hour)
		var l catalogLog
		applyCatalogPrices(c, l.logf)
		if got := analytics.PricingNow().Source; got != "builtin" {
			t.Fatalf("Source = %q, want builtin", got)
		}
		if l.n() != 0 {
			t.Fatalf("logged %v", l.lines)
		}
	})
	t.Run("entries that fail are not used and one fixed line is logged", func(t *testing.T) {
		useBuiltinAfter(t)
		c := goodCatalogCache(t)
		c.Prices.Entries = append(c.Prices.Entries, analytics.PriceEntry{Key: "SECRET-ENTRY-VALUE", Input: 1, Output: 2, CacheRead: 0.1})
		var raw []string
		applyCatalogPrices(c, func(f string, a ...any) { raw = append(raw, f+" "+fmtArgs(a)) })
		if got := analytics.PricingNow().Source; got != "builtin" {
			t.Fatalf("Source = %q, want builtin", got)
		}
		if len(raw) != 1 {
			t.Fatalf("logged %d lines, want 1: %v", len(raw), raw)
		}
		if strings.Contains(raw[0], "SECRET") {
			t.Fatalf("the log line carries an entry value: %q", raw[0])
		}
	})
}

// fmtArgs formats every argument, so a log assertion sees whatever was passed.
func fmtArgs(a []any) string {
	parts := make([]string, len(a))
	for i, x := range a {
		parts[i] = fmt.Sprint(x)
	}
	return strings.Join(parts, " ")
}

// fakeCatalog is the pricing page for a pass test: it fails like a dead network
// while down is set and answers with the page otherwise. It counts requests.
type fakeCatalog struct {
	srv  *httptest.Server
	down atomic.Bool
	hits atomic.Int32 // requests for the pricing page (what the pace tests count)
	// The models list: modelsStatus is the status it answers with (0 means 200 with
	// a list) and modelHits the requests it got.
	modelsStatus atomic.Int32
	modelHits    atomic.Int32
}

func newFakeCatalog(t *testing.T) *fakeCatalog {
	t.Helper()
	f := &fakeCatalog{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			f.modelHits.Add(1)
			if st := int(f.modelsStatus.Load()); st != 0 {
				w.WriteHeader(st)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-test-1","display_name":"Test One","created_at":"2026-12-01T00:00:00Z"}],"has_more":false,"last_id":"claude-test-1"}`))
			return
		}
		_, _ = w.Write(catalogPage())
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCatalog) checker(now *time.Time) modelcatalog.Checker {
	inner := f.srv.Client().Transport
	return modelcatalog.Checker{
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/v1/models" {
				f.hits.Add(1)
			}
			if f.down.Load() {
				return nil, errors.New("dial tcp SECRET-HOST:443: connection refused")
			}
			return inner.RoundTrip(r)
		})},
		PricePageURL:  f.srv.URL,
		ModelsBaseURL: f.srv.URL,
		Now:           func() time.Time { return *now },
	}
}

// checkerWithToken is checker with an account token to list models with.
func (f *fakeCatalog) checkerWithToken(now *time.Time) modelcatalog.Checker {
	k := f.checker(now)
	k.Token = func() (string, string) { return "tok-TEST", "" }
	return k
}

func TestModelCatalogPassLogsClassChangesOnly(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	logf := func(format string, args ...any) { raw = append(raw, format+" "+fmtArgs(args)) }
	pass := modelCatalogPass(config.Config{}, dir, f.checker(&now), nil, nil, logf)

	f.down.Store(true)
	pass(context.Background())
	if len(raw) != 1 {
		t.Fatalf("after the first failed pass: %v", raw)
	}
	now = now.Add(2 * time.Hour) // the failed check is due again an hour on
	pass(context.Background())
	if len(raw) != 1 {
		t.Fatalf("a repeated class logged again: %v", raw)
	}
	if got := analytics.PricingNow().Source; got != "builtin" {
		t.Fatalf("a failed pass changed the table: %q", got)
	}
	f.down.Store(false)
	now = now.Add(2 * time.Hour)
	pass(context.Background())
	if len(raw) != 2 {
		t.Fatalf("three passes (unreachable, unreachable, ok) logged %d lines, want 2: %v", len(raw), raw)
	}
	for _, l := range raw {
		if strings.Contains(l, "SECRET") || strings.Contains(l, f.srv.URL) || strings.Contains(l, "127.0.0.1") {
			t.Fatalf("a log line carries a network detail: %q", l)
		}
	}
	if !strings.Contains(raw[0], modelcatalog.ClassUnreachable) || !strings.Contains(raw[1], modelcatalog.ClassOK) {
		t.Fatalf("lines do not name the classes: %v", raw)
	}
	if got := analytics.PricingNow().Source; got != "page" {
		t.Fatalf("an ok pass did not apply the prices: %q", got)
	}
}

func TestModelCatalogPassOffMakesNoRequest(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	off := false
	var raw []string
	pass := modelCatalogPass(config.Config{ModelCatalogCheck: &off}, dir, f.checker(&now), nil, nil, func(format string, args ...any) { raw = append(raw, format) })
	pass(context.Background())
	pass(context.Background())
	if n := f.hits.Load(); n != 0 {
		t.Fatalf("model_catalog_check false made %d request(s)", n)
	}
	c, err := modelcatalog.LoadCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Prices.State != modelcatalog.ClassOff {
		t.Fatalf("state = %q, want off", c.Prices.State)
	}
	if len(raw) != 0 {
		t.Fatalf("an off switch is not a problem to log: %v", raw)
	}
}

func TestModelCatalogPassShutdownIsNotLogged(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	pass := modelCatalogPass(config.Config{}, dir, f.checker(&now), nil, nil, func(format string, args ...any) { raw = append(raw, format) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pass(ctx)
	if len(raw) != 0 {
		t.Fatalf("a cancelled pass logged %v", raw)
	}
	if _, err := os.Stat(dir + "/" + modelcatalog.CacheFile); err == nil {
		t.Fatal("a cancelled pass wrote the cache")
	}
}

func TestModelCatalogCheckOn(t *testing.T) {
	f, tr := false, true
	for _, tc := range []struct {
		name string
		c    config.Config
		want bool
	}{
		{"absent", config.Config{}, true},
		{"false", config.Config{ModelCatalogCheck: &f}, false},
		{"true", config.Config{ModelCatalogCheck: &tr}, true},
	} {
		if got := tc.c.ModelCatalogCheckOn(); got != tc.want {
			t.Errorf("%s: ModelCatalogCheckOn() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The cached prices must be in place before the ingester reads its first
// transcript, or that pass prices the whole history from the built-in table.
// The pins read main.go, as TestServeWiresTheAppsEngine does.
func TestCatalogLoadsBeforeIngest(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	// Only code lines count: a comment that names a call must not satisfy the pin.
	var code []string
	for _, ln := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(ln), "//") {
			code = append(code, ln)
		}
	}
	src := strings.Join(code, "\n")
	const start = "combine.startWith(analyticsCtx, passes," // which starts it
	si := strings.Index(src, start)
	if si < 0 {
		t.Fatalf("main.go no longer starts the ingester with %q", start)
	}
	for _, call := range []string{"modelcatalog.LoadCache(", "applyCatalogPrices("} {
		i := strings.Index(src, call)
		if i < 0 {
			t.Fatalf("main.go never calls %s", call)
		}
		if i > si {
			t.Fatalf("main.go calls %s after it starts the ingester", call)
		}
	}
	if !strings.Contains(src, "modelCatalogPass(") {
		t.Fatal("main.go does not schedule the daily pass (modelCatalogPass)")
	}
	if !strings.Contains(src, "StopModelCatalog:") {
		t.Fatal("main.go does not stop the daily pass at shutdown (StopModelCatalog)")
	}
}

func TestAwaitShutdownStopsModelCatalog(t *testing.T) {
	stopped := false
	sig := make(chan os.Signal, 1)
	sig <- syscall.SIGTERM
	awaitShutdown(sig, shutdownSteps{
		DetachAll:        func() int { return 0 },
		StopAnalytics:    func() {},
		StopModelCatalog: func() { stopped = true },
		ShutdownHTTP:     func(context.Context) error { return nil },
	}, func(string, ...any) {})
	if !stopped {
		t.Fatal("shutdown left the model catalog pass running")
	}
}

func TestLogCatalogLoadUsesFixedTexts(t *testing.T) {
	const secret = "/home/user/SECRET-DIR/model-catalog.json"
	for _, tc := range []struct {
		name string
		err  error
		want string // empty: no line
	}{
		{"nil", nil, ""},
		{"newer", datacompat.Newer(secret, "version 99, this build understands 1"), "model catalog: model-catalog.json is from a newer CuliBox, left as it is"},
		{"unreadable", modelcatalog.ErrCacheUnreadable, "model catalog: model-catalog.json is unreadable, built-in prices stay in use"},
		{"other error", errors.New("open " + secret + ": permission denied"), "model catalog: model-catalog.json is unreadable, built-in prices stay in use"},
	} {
		var raw []string
		logCatalogLoad(tc.err, func(f string, a ...any) { raw = append(raw, fmt.Sprintf(f, a...)) })
		switch {
		case tc.want == "" && len(raw) != 0:
			t.Errorf("%s: logged %v, want nothing", tc.name, raw)
		case tc.want != "" && (len(raw) != 1 || raw[0] != tc.want):
			t.Errorf("%s: logged %q, want exactly %q", tc.name, raw, tc.want)
		}
		for _, l := range raw {
			if strings.Contains(l, "SECRET") || strings.Contains(l, "permission denied") {
				t.Errorf("%s: the line carries the error: %q", tc.name, l)
			}
		}
	}
}

// hourlyHits runs pass at the clock's start and then every hour for 24 hours (25
// ticks) and returns how many requests the fake page got.
func hourlyHits(t *testing.T, f *fakeCatalog, now *time.Time, pass func(context.Context)) int32 {
	t.Helper()
	for i := 0; i < 25; i++ {
		pass(context.Background())
		*now = now.Add(time.Hour)
	}
	return f.hits.Load()
}

// The daily pace is kept in memory: a cache that is from a newer CuliBox is never
// written, so the file alone would make every hourly tick fetch again.
func TestModelCatalogPassKeepsItsPaceWithANewerCache(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	newer := []byte(`{"version": 99, "prices": {"state": "ok"}}`)
	if err := os.WriteFile(filepath.Join(dir, modelcatalog.CacheFile), newer, 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	pass := modelCatalogPass(config.Config{}, dir, f.checker(&now), nil, nil, func(format string, args ...any) { raw = append(raw, format+" "+fmtArgs(args)) })
	if n := hourlyHits(t, f, &now, pass); n != 2 {
		t.Fatalf("25 hourly ticks made %d requests, want 2 (one at the start, one 24 h later)", n)
	}
	if len(raw) != 1 {
		t.Fatalf("logged %d lines, want 1: %v", len(raw), raw)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, modelcatalog.CacheFile)); string(got) != string(newer) {
		t.Fatal("the newer cache file was rewritten")
	}
}

// A data dir that cannot be written is the same: the answer is never saved, so
// the file never says "not due".
func TestModelCatalogPassKeepsItsPaceWithAnUnsaveableDataDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	useBuiltinAfter(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if f, err := os.Create(filepath.Join(dir, "probe")); err == nil {
		f.Close()
		t.Skip("the directory is writable anyway")
	}
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	pass := modelCatalogPass(config.Config{}, dir, f.checker(&now), nil, nil, func(format string, args ...any) { raw = append(raw, format+" "+fmtArgs(args)) })
	if n := hourlyHits(t, f, &now, pass); n != 2 {
		t.Fatalf("25 hourly ticks made %d requests, want 2", n)
	}
	if len(raw) != 1 || !strings.Contains(raw[0], "could not save") {
		t.Fatalf("want one could-not-save line, got %v", raw)
	}
}

// After a failed class the pass waits an hour, not a day, and not less.
func TestModelCatalogPassRetriesAFailureAfterAnHour(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, modelcatalog.CacheFile), []byte(`{"version": 99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeCatalog(t)
	f.down.Store(true)
	now := time.Now().UTC()
	pass := modelCatalogPass(config.Config{}, dir, f.checker(&now), nil, nil, func(string, ...any) {})
	pass(context.Background())
	now = now.Add(30 * time.Minute)
	pass(context.Background())
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("a tick 30 minutes after a failure made a request (hits = %d)", n)
	}
	now = now.Add(30 * time.Minute)
	pass(context.Background())
	if n := f.hits.Load(); n != 2 {
		t.Fatalf("a tick an hour after a failure made no request (hits = %d)", n)
	}
}

// The prices state the web endpoint shows is the one the passes learned: held in
// memory, "" before anything is known, and moved by every pass that records an
// answer. A reader never triggers a request.
func TestCatalogStateFollowsThePass(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var st catalogState
	if got := st.get(); got != "" {
		t.Fatalf("state before any pass = %q, want the empty string", got)
	}
	pass := modelCatalogPass(config.Config{}, dir, f.checker(&now), &st, nil, func(string, ...any) {})

	f.down.Store(true)
	pass(context.Background())
	if got := st.get(); got != modelcatalog.ClassUnreachable {
		t.Fatalf("after a failed pass state = %q, want %q", got, modelcatalog.ClassUnreachable)
	}
	hits := f.hits.Load()
	for i := 0; i < 3; i++ {
		_ = st.get()
	}
	if f.hits.Load() != hits {
		t.Fatal("reading the state made a request")
	}
	f.down.Store(false)
	now = now.Add(2 * time.Hour)
	pass(context.Background())
	if got := st.get(); got != modelcatalog.ClassOK {
		t.Fatalf("after a good pass state = %q, want %q", got, modelcatalog.ClassOK)
	}
}

// A pass that is not due leaves the state alone, and the off switch shows as off.
func TestCatalogStateOffAndNotDue(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	off := false
	var st catalogState
	st.set(modelcatalog.ClassOK)
	pass := modelCatalogPass(config.Config{ModelCatalogCheck: &off}, dir, f.checker(&now), &st, nil, func(string, ...any) {})
	pass(context.Background())
	if got := st.get(); got != modelcatalog.ClassOff {
		t.Fatalf("state with the switch off = %q, want %q", got, modelcatalog.ClassOff)
	}
	var st2 catalogState
	st2.set("start-up value")
	pass2 := modelCatalogPass(config.Config{}, dir, f.checker(&now), &st2, nil, func(string, ...any) {})
	if err := modelcatalog.SaveCache(dir, goodCatalogCache(t)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute) // after the cache's stamp, a day short of due
	pass2(context.Background())
	if n := f.hits.Load(); n != 0 {
		t.Fatalf("a fresh cache made %d request(s)", n)
	}
	if got := st2.get(); got != "start-up value" {
		t.Fatalf("a pass that was not due changed the state to %q", got)
	}
}

// The server reads the state from the holder the passes write, and only with
// analytics on. The pins read main.go, as the others here do.
func TestCatalogStateIsWiredToTheServer(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	var code []string
	for _, ln := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(ln), "//") {
			code = append(code, ln)
		}
	}
	src := strings.Join(code, "\n")
	for _, want := range []string{
		"srv.PricesState = catalogPrices.get",
		"srv.ModelList = catalogModelList.get",
		"catalogPrices.set(catalogStartState(cfg, catalogCache))",
		"modelCatalogPass(cfg, dataDir, catalogChecker, &catalogPrices, &catalogModelList, log.Printf)",
		"catalogModelList.set(catalogStartModels(cfg, catalogCache))",
		"catalogChecker.Token = lnch.CatalogToken",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("main.go lacks %q", want)
		}
	}
	// Set beside srv.Analytics, so it exists only with analytics on.
	a, p := strings.Index(src, "srv.Analytics = svc"), strings.Index(src, "srv.PricesState = ")
	if a < 0 || p < a || p-a > 400 {
		t.Errorf("srv.PricesState is not set right after srv.Analytics (analytics %d, prices %d)", a, p)
	}
}

// With the switch off the state is "off" from the start, whatever the cache
// file says: the first pass is two minutes away and the page must not read
// "not checked yet" in the meantime. With the switch on the cache's state stands.
func TestCatalogStartStateIsOffWhenTheSwitchIsOff(t *testing.T) {
	off, on := false, true
	for _, cacheState := range []string{"", modelcatalog.ClassOK, modelcatalog.ClassFormatChanged} {
		c := &modelcatalog.Cache{}
		c.Prices.State = cacheState
		if got := catalogStartState(config.Config{ModelCatalogCheck: &off}, c); got != modelcatalog.ClassOff {
			t.Errorf("switch off, cache %q: state = %q, want %q", cacheState, got, modelcatalog.ClassOff)
		}
		for _, cfg := range []config.Config{{}, {ModelCatalogCheck: &on}} {
			if got := catalogStartState(cfg, c); got != cacheState {
				t.Errorf("switch on, cache %q: state = %q, want the cache's", cacheState, got)
			}
		}
	}
	if got := catalogStartState(config.Config{ModelCatalogCheck: &off}, nil); got != modelcatalog.ClassOff {
		t.Errorf("switch off, no cache: state = %q, want off", got)
	}
}

// With a token, a good first pass is quiet and records both sections in memory;
// without one the models class is said once.
func TestModelCatalogPassModelsSection(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	var ms catalogModels
	if got := ms.get(); got.State != "" || len(got.Models) != 0 {
		t.Fatalf("a new holder reads %+v", got)
	}
	pass := modelCatalogPass(config.Config{}, dir, f.checkerWithToken(&now), nil, &ms, func(format string, args ...any) { raw = append(raw, format+" "+fmtArgs(args)) })
	pass(context.Background())
	if len(raw) != 0 {
		t.Fatalf("a good first pass logged %v", raw)
	}
	if got := ms.get(); got.State != modelcatalog.ClassOK || len(got.Models) != 1 || got.Models[0].ID != "claude-test-1" {
		t.Fatalf("holder after a good pass: %+v", got)
	}
	if f.modelHits.Load() != 1 || f.hits.Load() != 1 {
		t.Fatalf("requests: models %d prices %d", f.modelHits.Load(), f.hits.Load())
	}
	c, _ := modelcatalog.LoadCache(dir)
	if c.Models.State != modelcatalog.ClassOK || len(c.Models.Models) != 1 {
		t.Fatalf("saved %+v", c.Models)
	}
	// The next hourly tick asks nothing.
	now = now.Add(time.Hour)
	pass(context.Background())
	if f.modelHits.Load() != 1 || f.hits.Load() != 1 {
		t.Fatalf("a tick an hour after a good answer asked again")
	}
}

// A failing models list is asked hourly, not every tick, keeps the last good
// list, logs its class once, and does not hold prices back or the other way round.
func TestModelCatalogPassModelsPaceIsItsOwn(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	var ms catalogModels
	pass := modelCatalogPass(config.Config{}, dir, f.checkerWithToken(&now), nil, &ms, func(format string, args ...any) { raw = append(raw, format+" "+fmtArgs(args)) })
	pass(context.Background()) // both ok
	f.modelsStatus.Store(401)
	for i := 0; i < 25; i++ { // hourly ticks for a day
		now = now.Add(time.Hour)
		pass(context.Background())
	}
	// Models: due 24 h after the good answer (once, at the 24th tick), then failing
	// answers hourly. Prices: due at the same moment, once.
	if f.hits.Load() != 2 {
		t.Fatalf("prices asked %d times in a day, want 2", f.hits.Load())
	}
	if got := ms.get(); got.State != modelcatalog.ClassRefused || len(got.Models) != 1 {
		t.Fatalf("holder after a refused list: %+v (the last good list must stay)", got)
	}
	if len(raw) != 1 || !strings.Contains(raw[0], "models: refused") || !strings.Contains(raw[0], "prices: ok") {
		t.Fatalf("log %v", raw)
	}
	before := f.modelHits.Load()
	now = now.Add(30 * time.Minute)
	pass(context.Background())
	if f.modelHits.Load() != before {
		t.Fatal("a failed list was asked again within the hour")
	}
	now = now.Add(31 * time.Minute)
	f.modelsStatus.Store(0)
	pass(context.Background())
	if f.modelHits.Load() != before+1 || ms.get().State != modelcatalog.ClassOK {
		t.Fatalf("a failed list was not retried after an hour: %+v", ms.get())
	}
	if len(raw) != 2 {
		t.Fatalf("recovery not logged once: %v", raw)
	}
}

func TestModelCatalogPassWithNoTokenSaysSoOnceAndAsksNothing(t *testing.T) {
	useBuiltinAfter(t)
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	var raw []string
	var ms catalogModels
	pass := modelCatalogPass(config.Config{}, t.TempDir(), f.checker(&now), nil, &ms, func(format string, args ...any) { raw = append(raw, format+" "+fmtArgs(args)) })
	for i := 0; i < 5; i++ {
		pass(context.Background())
		now = now.Add(time.Hour)
	}
	if f.modelHits.Load() != 0 {
		t.Fatalf("%d models requests with no token", f.modelHits.Load())
	}
	if ms.get().State != modelcatalog.ClassNoAccountToken {
		t.Fatalf("holder %+v", ms.get())
	}
	if len(raw) != 1 || !strings.Contains(raw[0], "models: no_account_token") {
		t.Fatalf("log %v", raw)
	}
}

// Off: no request of either kind, both sections off, the list stays in memory.
func TestModelCatalogPassOffMakesNoModelsRequest(t *testing.T) {
	useBuiltinAfter(t)
	dir := t.TempDir()
	f := newFakeCatalog(t)
	now := time.Now().UTC()
	pass := modelCatalogPass(config.Config{}, dir, f.checkerWithToken(&now), nil, nil, func(string, ...any) {})
	pass(context.Background())
	good, _ := modelcatalog.LoadCache(dir)
	f.hits.Store(0)
	f.modelHits.Store(0)

	off := false
	var ms catalogModels
	ms.set(catalogStartModels(config.Config{ModelCatalogCheck: &off}, good))
	if got := ms.get(); got.State != modelcatalog.ClassOff || len(got.Models) != 1 {
		t.Fatalf("start-up holder with the switch off: %+v", got)
	}
	offPass := modelCatalogPass(config.Config{ModelCatalogCheck: &off}, dir, f.checkerWithToken(&now), nil, &ms, func(string, ...any) {})
	offPass(context.Background())
	offPass(context.Background())
	if f.hits.Load() != 0 || f.modelHits.Load() != 0 {
		t.Fatalf("off made requests: prices %d models %d", f.hits.Load(), f.modelHits.Load())
	}
	c, _ := modelcatalog.LoadCache(dir)
	if c.Models.State != modelcatalog.ClassOff || len(c.Models.Models) != 1 {
		t.Fatalf("saved %+v", c.Models)
	}
	if got := ms.get(); got.State != modelcatalog.ClassOff || len(got.Models) != 1 {
		t.Fatalf("holder %+v", got)
	}
}

func TestCatalogStartModels(t *testing.T) {
	c := &modelcatalog.Cache{Models: modelcatalog.Models{State: modelcatalog.ClassOK, Models: []modelcatalog.Model{{ID: "claude-a"}}}}
	if got := catalogStartModels(config.Config{}, c); got.State != modelcatalog.ClassOK || len(got.Models) != 1 {
		t.Fatalf("on: %+v", got)
	}
	if got := catalogStartModels(config.Config{}, nil); got.State != "" {
		t.Fatalf("no cache: %+v", got)
	}
}

// The token reaches the provider's request and nothing else: not a log line, not
// the cache file, after the failure shapes the pass can meet.
func TestTokenNeverLeaksFromThePass(t *testing.T) {
	useBuiltinAfter(t)
	const tok = "tok-TEST"
	for name, status := range map[string]int32{"ok": 0, "refused": 401, "bad answer": 500} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f := newFakeCatalog(t)
			f.modelsStatus.Store(status)
			now := time.Now().UTC()
			var lg catalogLog
			var ms catalogModels
			pass := modelCatalogPass(config.Config{}, dir, f.checkerWithToken(&now), nil, &ms, lg.logf)
			pass(context.Background())
			f.down.Store(true) // the network dies: the transport's error text holds the address
			now = now.Add(48 * time.Hour)
			pass(context.Background())
			lg.mu.Lock()
			defer lg.mu.Unlock()
			if strings.Contains(strings.Join(lg.lines, "\n"), tok) {
				t.Fatalf("a log line carries the token: %v", lg.lines)
			}
			b, _ := os.ReadFile(filepath.Join(dir, modelcatalog.CacheFile))
			if strings.Contains(string(b), tok) || strings.Contains(fmt.Sprintf("%+v", ms.get()), tok) {
				t.Fatalf("the cache or the holder carries the token: %s", b)
			}
		})
	}
	// The request-time failure with the token in the error text.
	dir := t.TempDir()
	var lg catalogLog
	now := time.Now().UTC()
	k := modelcatalog.Checker{
		Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("boom " + r.Header.Get("Authorization"))
		})},
		PricePageURL: "http://pricing.invalid/", ModelsBaseURL: "http://models.invalid",
		Token: func() (string, string) { return tok, "" }, Now: func() time.Time { return now },
	}
	modelCatalogPass(config.Config{}, dir, k, nil, nil, lg.logf)(context.Background())
	b, _ := os.ReadFile(filepath.Join(dir, modelcatalog.CacheFile))
	if strings.Contains(strings.Join(lg.lines, "\n"), tok) || strings.Contains(string(b), tok) {
		t.Fatalf("the transport's error text leaked: %v %s", lg.lines, b)
	}
	if len(lg.lines) != 1 || !strings.Contains(lg.lines[0], "models: unreachable") {
		t.Fatalf("log %v", lg.lines)
	}
}
