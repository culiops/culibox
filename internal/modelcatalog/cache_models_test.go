package modelcatalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelsDue(t *testing.T) {
	at := func(state string, ago time.Duration) *Cache {
		return &Cache{Models: Models{State: state, CheckedAt: t0.Add(-ago)}}
	}
	cases := []struct {
		name string
		c    *Cache
		want bool
	}{
		{"nil cache", nil, true},
		{"never asked", &Cache{}, true},
		{"off", at(ClassOff, time.Minute), true},
		{"zero stamp", &Cache{Models: Models{State: ClassOK}}, true},
		{"stamp in the future", at(ClassOK, -time.Hour), true},
		{"ok an hour ago", at(ClassOK, time.Hour), false},
		{"ok 23h ago", at(ClassOK, 23*time.Hour), false},
		{"ok 24h ago", at(ClassOK, 24*time.Hour), true},
		{"refused 30m ago", at(ClassRefused, 30*time.Minute), false},
		{"refused 1h ago", at(ClassRefused, time.Hour), true},
		{"unreachable 59m ago", at(ClassUnreachable, 59*time.Minute), false},
		{"bad answer 1h ago", at(ClassBadAnswer, time.Hour), true},
		{"no account token 30m ago", at(ClassNoAccountToken, 30*time.Minute), false},
		{"no account token 1h ago", at(ClassNoAccountToken, time.Hour), true},
		{"store locked 59m ago", at(ClassStoreLocked, 59*time.Minute), false},
		{"store locked 1h ago", at(ClassStoreLocked, time.Hour), true},
	}
	for _, tc := range cases {
		if got := ModelsDue(tc.c, t0); got != tc.want {
			t.Errorf("%s: ModelsDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestModelsSectionRoundTripAndSanitised(t *testing.T) {
	dir := t.TempDir()
	want := &Cache{Version: cacheVersion, Models: Models{CheckedAt: t0, State: ClassOK, Models: []Model{
		{ID: "claude-a-1", Label: "A", Created: t0.Add(-time.Hour)},
	}}}
	if err := SaveCache(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := loadCache(dir, t0)
	if err != nil || got.Models.State != ClassOK || len(got.Models.Models) != 1 || got.Models.Models[0] != want.Models.Models[0] {
		t.Fatalf("round trip: %+v, %v", got, err)
	}

	t.Run("an older file has no models section", func(t *testing.T) {
		d := t.TempDir()
		writeCache(t, d, `{"version":1,"prices":{"state":"ok"}}`)
		c, err := loadCache(d, t0)
		if err != nil || c.Models.State != "" || !ModelsDue(c, t0) {
			t.Fatalf("%+v, %v", c, err)
		}
	})
	t.Run("an unknown state reads bad_answer", func(t *testing.T) {
		for _, s := range []string{"bogus", ClassFormatChanged} {
			d := t.TempDir()
			writeCache(t, d, fmt.Sprintf(`{"version":1,"models":{"state":%q,"checkedAt":%q}}`, s, t0.Format(time.RFC3339)))
			c, _ := loadCache(d, t0)
			if c.Models.State != ClassBadAnswer {
				t.Errorf("state %q read as %q", s, c.Models.State)
			}
		}
	})
	t.Run("every class we write is kept", func(t *testing.T) {
		for _, s := range []string{ClassOK, ClassOff, ClassNoAccountToken, ClassStoreLocked, ClassUnreachable, ClassRefused, ClassBadAnswer} {
			d := t.TempDir()
			writeCache(t, d, fmt.Sprintf(`{"version":1,"models":{"state":%q}}`, s))
			if c, _ := loadCache(d, t0); c.Models.State != s {
				t.Errorf("state %q read as %q", s, c.Models.State)
			}
		}
	})
	t.Run("a stamp far ahead drops the list and the stamp", func(t *testing.T) {
		d := t.TempDir()
		future := t0.Add(48 * time.Hour).Format(time.RFC3339)
		writeCache(t, d, fmt.Sprintf(`{"version":1,"models":{"state":"ok","checkedAt":%q,"models":[{"id":"claude-a"}]}}`, future))
		c, _ := loadCache(d, t0)
		if len(c.Models.Models) != 0 || !c.Models.CheckedAt.IsZero() || !ModelsDue(c, t0) {
			t.Fatalf("%+v", c.Models)
		}
	})
	t.Run("ids that are not the shape of a model id are dropped", func(t *testing.T) {
		d := t.TempDir()
		writeCache(t, d, fmt.Sprintf(`{"version":1,"models":{"state":"ok","checkedAt":%q,"models":[
			{"id":"claude-a"},{"id":"-flag"},{"id":"A B"},{"id":""},{"id":"claude-b[1m]"},{"id":"UPPER"}]}}`, t0.Format(time.RFC3339)))
		c, _ := loadCache(d, t0)
		var ids []string
		for _, m := range c.Models.Models {
			ids = append(ids, m.ID)
		}
		if strings.Join(ids, ",") != "claude-a,claude-b[1m]" {
			t.Fatalf("ids %v", ids)
		}
	})
	t.Run("a list over the cap is cut", func(t *testing.T) {
		d := t.TempDir()
		var b strings.Builder
		for i := 0; i < maxModels+50; i++ {
			fmt.Fprintf(&b, `{"id":"claude-m%d"},`, i)
		}
		writeCache(t, d, fmt.Sprintf(`{"version":1,"models":{"state":"ok","checkedAt":%q,"models":[%s{"id":"claude-z"}]}}`, t0.Format(time.RFC3339), b.String()))
		c, _ := loadCache(d, t0)
		if len(c.Models.Models) != maxModels {
			t.Fatalf("%d models", len(c.Models.Models))
		}
	})
}

// modelsServer answers the pricing page on /pricing and the models list on /v1/models.
func modelsServer(t *testing.T, listStatus int) (srv *httptest.Server, priceHits, modelHits *atomic.Int32) {
	t.Helper()
	priceHits, modelHits = new(atomic.Int32), new(atomic.Int32)
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pricing":
			priceHits.Add(1)
			_, _ = w.Write(pageExcerpt())
		case "/v1/models":
			modelHits.Add(1)
			if listStatus != 200 {
				w.WriteHeader(listStatus)
				return
			}
			fmt.Fprint(w, page(`{"id":"claude-a","display_name":"A","created_at":"2026-01-01T00:00:00Z"}`, false, "claude-a"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, priceHits, modelHits
}

func bothChecker(srv *httptest.Server, now func() time.Time) Checker {
	return Checker{Client: srv.Client(), PricePageURL: srv.URL + "/pricing", ModelsBaseURL: srv.URL, Token: okToken, Now: now}
}

func TestRunIfDueBothSections(t *testing.T) {
	srv, ph, mh := modelsServer(t, 200)
	dir := t.TempDir()
	now := t0
	k := bothChecker(srv, func() time.Time { return now })

	c, changed, err := RunIfDue(context.Background(), k, dir, true)
	if err != nil || !changed || c.Prices.State != ClassOK || c.Models.State != ClassOK || len(c.Models.Models) != 1 {
		t.Fatalf("first run: %+v changed %v err %v", c, changed, err)
	}
	if ph.Load() != 1 || mh.Load() != 1 {
		t.Fatalf("requests prices %d models %d", ph.Load(), mh.Load())
	}
	disk, _ := loadCache(dir, now)
	if disk.Models.State != ClassOK || len(disk.Models.Models) != 1 {
		t.Fatalf("on disk %+v", disk.Models)
	}
	// Not due: nothing asked, nothing changed.
	now = t0.Add(time.Hour)
	if _, changed, _ := RunIfDue(context.Background(), k, dir, true); changed || ph.Load() != 1 || mh.Load() != 1 {
		t.Fatalf("a fresh cache was asked again (changed %v)", changed)
	}
}

// Each section is on its own due time: a failed models answer is asked again an
// hour on, while a good prices answer stands for a day.
func TestRunIfDueSectionsKeepSeparatePace(t *testing.T) {
	srv, ph, mh := modelsServer(t, 401)
	dir := t.TempDir()
	now := t0
	k := bothChecker(srv, func() time.Time { return now })
	c, changed, err := RunIfDue(context.Background(), k, dir, true)
	if err != nil || !changed || c.Prices.State != ClassOK || c.Models.State != ClassRefused {
		t.Fatalf("%+v %v %v", c, changed, err)
	}
	now = t0.Add(90 * time.Minute)
	c, changed, _ = RunIfDue(context.Background(), k, dir, true)
	if !changed || ph.Load() != 1 || mh.Load() != 2 || c.Prices.State != ClassOK || !c.Prices.CheckedAt.Equal(t0) {
		t.Fatalf("prices %d models %d changed %v prices stamp %v", ph.Load(), mh.Load(), changed, c.Prices.CheckedAt)
	}
	// The allow set holds one back even when it is due.
	now = t0.Add(5 * time.Hour)
	if _, changed, _ := RunSections(context.Background(), k, dir, true, SectionPrices); changed || mh.Load() != 2 {
		t.Fatalf("models asked though not allowed (changed %v)", changed)
	}
	if _, changed, _ := RunSections(context.Background(), k, dir, true, SectionModels); !changed || mh.Load() != 3 {
		t.Fatalf("models not asked (hits %d)", mh.Load())
	}
}

func TestRunIfDueOffMakesNoRequestOfEitherKind(t *testing.T) {
	srv, ph, mh := modelsServer(t, 200)
	dir := t.TempDir()
	k := bothChecker(srv, func() time.Time { return t0 })
	if _, _, err := RunIfDue(context.Background(), k, dir, true); err != nil {
		t.Fatal(err)
	}
	ph.Store(0)
	mh.Store(0)
	c, changed, err := RunIfDue(context.Background(), k, dir, false)
	if err != nil || !changed || c.Prices.State != ClassOff || c.Models.State != ClassOff {
		t.Fatalf("%+v %v %v", c, changed, err)
	}
	if len(c.Models.Models) != 1 || len(c.Prices.Entries) == 0 {
		t.Fatal("off dropped the last good data")
	}
	if ph.Load() != 0 || mh.Load() != 0 {
		t.Fatalf("requests with the switch off: prices %d models %d", ph.Load(), mh.Load())
	}
	if _, changed, _ := RunIfDue(context.Background(), k, dir, false); changed {
		t.Error("off over off reported a change")
	}
	// An older file whose models section is missing is recorded off too.
	d := t.TempDir()
	writeCache(t, d, `{"version":1,"prices":{"state":"off"}}`)
	c, changed, _ = RunIfDue(context.Background(), k, d, false)
	if !changed || c.Models.State != ClassOff {
		t.Fatalf("%+v %v", c.Models, changed)
	}
}

func TestRunIfDueCancelledDuringModelsWritesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mh atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pricing" {
			_, _ = w.Write(pageExcerpt())
			return
		}
		mh.Add(1)
		cancel() // shutdown arrives while the models list is being asked
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	c, changed, err := RunIfDue(ctx, bothChecker(srv, func() time.Time { return t0 }), dir, true)
	if !errors.Is(err, context.Canceled) || changed {
		t.Fatalf("err %v changed %v", err, changed)
	}
	if c.Prices.State != "" || c.Models.State != "" {
		t.Fatalf("the returned cache is not the one loaded: %+v", c)
	}
	if mh.Load() != 1 {
		t.Fatalf("models asked %d times", mh.Load())
	}
	if readAllCount(t, dir) != 0 {
		t.Error("a cancelled run wrote the cache")
	}
}

func readAllCount(t *testing.T, dir string) int { return len(readAll(t, dir)) }

// A checker with no token still runs prices, and records no_account_token with no
// models request.
func TestRunIfDueNilTokenRecordsNoAccountToken(t *testing.T) {
	srv, ph, mh := modelsServer(t, 200)
	k := bothChecker(srv, func() time.Time { return t0 })
	k.Token = nil
	c, _, err := RunIfDue(context.Background(), k, t.TempDir(), true)
	if err != nil || c.Prices.State != ClassOK || c.Models.State != ClassNoAccountToken || mh.Load() != 0 || ph.Load() != 1 {
		t.Fatalf("%+v %v models %d", c, err, mh.Load())
	}
}
