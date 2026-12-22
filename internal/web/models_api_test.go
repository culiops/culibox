package web

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/modelcatalog"
)

// GET /api/models serves what the daemon last learned about the provider's model
// list: the function the server was given is read, and nothing is fetched.
func TestModelsEndpoint(t *testing.T) {
	s, _ := routedServer(t)
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	calls := 0
	s.ModelList = func() modelcatalog.Models {
		calls++
		return modelcatalog.Models{
			CheckedAt: at,
			State:     "ok",
			Models: []modelcatalog.Model{
				{ID: "claude-opus-5-6", Label: "Claude Opus 5.6", Created: at.Add(-24 * time.Hour)},
				{ID: "claude-sonnet-5-6", Label: "Claude Sonnet 5.6", Created: at.Add(-48 * time.Hour)},
			},
		}
	}
	h, ck := s.Handler(), issueCookie(t, s)

	w := analyticsReq(h, "GET", "/api/models", ck)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/models = %d: %s", w.Code, w.Body)
	}
	var got struct {
		Models []struct {
			ID      string    `json:"id"`
			Label   string    `json:"label"`
			Created time.Time `json:"created"`
		} `json:"models"`
		State     string    `json:"state"`
		CheckedAt time.Time `json:"checkedAt"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	if got.State != "ok" || !got.CheckedAt.Equal(at) {
		t.Errorf("state %q checkedAt %v, want ok at %v", got.State, got.CheckedAt, at)
	}
	if len(got.Models) != 2 || got.Models[0].ID != "claude-opus-5-6" || got.Models[0].Label != "Claude Opus 5.6" ||
		!got.Models[0].Created.Equal(at.Add(-24*time.Hour)) || got.Models[1].ID != "claude-sonnet-5-6" {
		t.Errorf("models = %+v", got.Models)
	}
	if calls != 1 {
		t.Errorf("the cache reader was called %d times for one GET, want 1", calls)
	}

	for _, method := range []string{"POST", "PUT", "DELETE"} {
		if w := analyticsReq(h, method, "/api/models", ck); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /api/models = %d, want 405", method, w.Code)
		}
	}
	if w := analyticsReq(h, "GET", "/api/models", nil); w.Code == http.StatusOK {
		t.Error("GET /api/models with no credential = 200, want it refused")
	}
	if calls != 1 {
		t.Errorf("a refused call read the cache: %d calls", calls)
	}
}

// With no cache (no ModelList, or a section never asked) the answer is an empty
// list, not null, and the state of a never-checked section (empty).
func TestModelsEndpointWithNoCacheFile(t *testing.T) {
	for name, fn := range map[string]func() modelcatalog.Models{
		"no reader":     nil,
		"never checked": func() modelcatalog.Models { return modelcatalog.Models{} },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := routedServer(t)
			s.ModelList = fn
			w := analyticsReq(s.Handler(), "GET", "/api/models", issueCookie(t, s))
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/models = %d: %s", w.Code, w.Body)
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			if string(m["models"]) != "[]" {
				t.Errorf("models = %s, want []", m["models"])
			}
			if string(m["state"]) != `""` {
				t.Errorf("state = %s, want an empty string", m["state"])
			}
			if _, ok := m["checkedAt"]; !ok {
				t.Errorf("no checkedAt: %s", w.Body)
			}
		})
	}
}

// A GET handler never starts a fetch: the handler's source names no HTTP client
// and no checker.
func TestModelsHandlerNeverFetches(t *testing.T) {
	b, err := os.ReadFile("models_api.go")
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
	for _, bad := range []string{"http.Get", "http.Client", "http.NewRequest", "http.DefaultClient", "Checker", "RunIfDue", "Fetch", "Token"} {
		if strings.Contains(src, bad) {
			t.Errorf("models_api.go mentions %q: a GET must only read the cache", bad)
		}
	}
}
