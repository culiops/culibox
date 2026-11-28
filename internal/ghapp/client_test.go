package ghapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkHeaders(t *testing.T, r *http.Request, bearer string) {
	t.Helper()
	if got := r.Header.Get("Authorization"); got != "Bearer "+bearer {
		t.Errorf("Authorization = %q", got)
	}
	if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
		t.Errorf("Accept = %q", got)
	}
	if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
		t.Errorf("api version = %q", got)
	}
	if got := r.Header.Get("User-Agent"); got != "agent-box" {
		t.Errorf("User-Agent = %q", got)
	}
}

func TestClientCreateTokenBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/app/installations/42/access_tokens" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		checkHeaders(t, r, "jwt-1")
		b, _ := io.ReadAll(r.Body)
		want := `{"repositories":["a","b"],"permissions":{"contents":"read"}}`
		if strings.TrimSpace(string(b)) != want {
			t.Errorf("body = %s", b)
		}
		w.WriteHeader(201)
		io.WriteString(w, `{"token":"ghs_x","expires_at":"2026-10-19T12:00:00Z"}`)
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL}
	tok, err := c.CreateToken(context.Background(), "jwt-1", 42, []string{"a", "b"}, map[string]string{"contents": "read"})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Value != "ghs_x" || !tok.ExpiresAt.Equal(time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("token = %+v", tok)
	}
}

func TestClientInstallationID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/repos/o/r/installation" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		checkHeaders(t, r, "jwt-1")
		io.WriteString(w, `{"id":77}`)
	}))
	defer srv.Close()
	id, err := Client{BaseURL: srv.URL}.InstallationID(context.Background(), "jwt-1", "o", "r")
	if err != nil || id != 77 {
		t.Fatalf("id=%d err=%v", id, err)
	}
}

func TestClientErrorMapping(t *testing.T) {
	long := strings.Repeat("x", 500)
	cases := []struct {
		status int
		body   string
	}{
		{404, `{"message":"Not Found"}`},
		{422, `{"message":"permissions not granted"}`},
		{500, `{"message":"` + long + `"}`},
	}
	var cur int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(cases[cur].status)
		io.WriteString(w, cases[cur].body)
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL}
	ctx := context.Background()

	cur = 0
	if _, err := c.InstallationID(ctx, "j", "o", "r"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("404: %v", err)
	}
	cur = 1
	_, err := c.CreateToken(ctx, "j", 1, []string{"r"}, nil)
	var se *ScopeError
	if !errors.As(err, &se) || se.Msg != "permissions not granted" {
		t.Fatalf("422: %v", err)
	}
	cur = 2
	_, err = c.CreateToken(ctx, "j", 1, []string{"r"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 500 {
		t.Fatalf("500: %v", err)
	}
	if len(ae.Msg) > 300 {
		t.Fatalf("message not capped: %d", len(ae.Msg))
	}
}

func TestClientRevoke(t *testing.T) {
	status := 204
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "DELETE" || r.URL.Path != "/installation/token" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		checkHeaders(t, r, "ghs_tok")
		w.WriteHeader(status)
		if status != 204 {
			io.WriteString(w, `{"message":"Bad credentials"}`)
		}
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL}
	if err := c.Revoke(context.Background(), "ghs_tok"); err != nil {
		t.Fatal(err)
	}
	status = 401
	err := c.Revoke(context.Background(), "ghs_tok")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 401 {
		t.Fatalf("401: %v", err)
	}
	if strings.Contains(err.Error(), "ghs_tok") {
		t.Fatal("error leaks token")
	}
}

func TestClientTimesOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL, HTTP: &http.Client{Timeout: 100 * time.Millisecond}}
	start := time.Now()
	_, err := c.InstallationID(context.Background(), "j", "o", "r")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 0 {
		t.Fatalf("want APIError status 0, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("took too long")
	}
}

func TestClientNoRedirectFollow(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/x", http.StatusFound)
	}))
	defer srv.Close()
	_, err := Client{BaseURL: srv.URL}.InstallationID(context.Background(), "j", "o", "r")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 302 {
		t.Fatalf("want APIError 302, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("redirect was followed")
	}
}

func TestClientFindInstallationAcrossPages(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/app/installations" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		checkHeaders(t, r, "j")
		q := r.URL.Query()
		if q.Get("per_page") != "100" {
			t.Errorf("per_page = %q", q.Get("per_page"))
		}
		pages = append(pages, q.Get("page"))
		if q.Get("page") == "1" {
			var sb strings.Builder
			sb.WriteString("[")
			for i := 0; i < 100; i++ {
				if i > 0 {
					sb.WriteString(",")
				}
				fmt.Fprintf(&sb, `{"id":%d,"account":{"login":"a%d"}}`, i+1, i)
			}
			sb.WriteString("]")
			io.WriteString(w, sb.String())
			return
		}
		io.WriteString(w, `[{"id":77,"account":{"login":"Acme"}}]`)
	}))
	defer srv.Close()
	id, err := Client{BaseURL: srv.URL}.FindInstallation(context.Background(), "j", "acme")
	if err != nil || id != 77 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	if strings.Join(pages, ",") != "1,2" {
		t.Fatalf("pages = %v", pages)
	}
}

func TestClientFindInstallationNone(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		io.WriteString(w, `[{"id":1,"account":{"login":"other"}}]`)
	}))
	defer srv.Close()
	_, err := Client{BaseURL: srv.URL}.FindInstallation(context.Background(), "j", "acme")
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err = %v", err)
	}
	if n.Load() != 1 {
		t.Fatalf("requests = %d", n.Load())
	}
}

// A 200 whose body is not a list (null, an object) is a malformed answer, never
// "not installed": that answer refuses a profile save.
func TestClientFindInstallationMalformedIsNotNotInstalled(t *testing.T) {
	for _, body := range []string{`null`, `{}`, ``} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
		_, err := Client{BaseURL: srv.URL}.FindInstallation(context.Background(), "j", "acme")
		srv.Close()
		var ae *APIError
		if errors.Is(err, ErrNotInstalled) || !errors.As(err, &ae) || !strings.Contains(ae.Msg, "malformed") {
			t.Errorf("body %q: err = %v", body, err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }))
	defer srv.Close()
	if _, err := (Client{BaseURL: srv.URL}).FindInstallation(context.Background(), "j", "acme"); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("an empty list is not installed: %v", err)
	}
}

func TestClientFindInstallationPageCap(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		var sb strings.Builder
		sb.WriteString("[")
		for i := 0; i < 100; i++ {
			if i > 0 {
				sb.WriteString(",")
			}
			fmt.Fprintf(&sb, `{"id":%d,"account":{"login":"a%d"}}`, i+1, i)
		}
		sb.WriteString("]")
		io.WriteString(w, sb.String())
	}))
	defer srv.Close()
	_, err := Client{BaseURL: srv.URL}.FindInstallation(context.Background(), "j", "acme")
	var ae *APIError
	if !errors.As(err, &ae) || errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err = %v", err)
	}
	if ae.Msg != "more than 1000 installations; not searched further" {
		t.Fatalf("msg = %q", ae.Msg)
	}
	if n.Load() != 10 {
		t.Fatalf("requests = %d", n.Load())
	}
}

func TestClientFindInstallationNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"message":"Bad credentials"}`)
	}))
	defer srv.Close()
	_, err := Client{BaseURL: srv.URL}.FindInstallation(context.Background(), "j", "acme")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 401 {
		t.Fatalf("err = %v", err)
	}
}

func TestClientAppSlug(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
		bad    int // 0 = success; else the APIError status expected
	}{
		{"ok", 200, `{"slug":"cb-dev"}`, "cb-dev", 0},
		{"bad slug", 200, `{"slug":"Bad/Slug"}`, "", 200},
		{"unauthorized", 401, `{"message":"A JSON web token could not be decoded"}`, "", 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/app" {
					t.Errorf("%s %s", r.Method, r.URL.Path)
				}
				checkHeaders(t, r, "j")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			got, err := Client{BaseURL: srv.URL}.AppSlug(context.Background(), "j")
			if tc.bad == 0 {
				if err != nil || got != tc.want {
					t.Fatalf("got=%q err=%v", got, err)
				}
				return
			}
			var ae *APIError
			if !errors.As(err, &ae) || ae.Status != tc.bad || got != "" {
				t.Fatalf("got=%q err=%v", got, err)
			}
		})
	}
}

func TestClientCreateMetadataTokenBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/app/installations/9/access_tokens" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		checkHeaders(t, r, "j")
		var got map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		want := map[string]any{"permissions": map[string]any{"metadata": "read"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("body = %v", got)
		}
		w.WriteHeader(201)
		io.WriteString(w, `{"token":"ghs_l","expires_at":"2026-10-19T12:00:00Z"}`)
	}))
	defer srv.Close()
	tok, err := Client{BaseURL: srv.URL}.CreateMetadataToken(context.Background(), "j", 9)
	if err != nil || tok.Value != "ghs_l" {
		t.Fatalf("tok=%+v err=%v", tok, err)
	}
}

func TestClientCreateMetadataTokenErrors(t *testing.T) {
	for status, check := range map[int]func(error) bool{
		422: func(err error) bool { var se *ScopeError; return errors.As(err, &se) },
		403: func(err error) bool { var ae *APIError; return errors.As(err, &ae) && ae.Status == 403 },
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			io.WriteString(w, `{"message":"no"}`)
		}))
		_, err := Client{BaseURL: srv.URL}.CreateMetadataToken(context.Background(), "j", 9)
		srv.Close()
		if !check(err) {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
}

// repoPage writes a /installation/repositories page of n repositories named
// by name(i).
func repoPage(w io.Writer, n int, name func(i int) string) {
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf(`{"name":%q}`, name(i))
	}
	fmt.Fprintf(w, `{"total_count":9999,"repositories":[%s]}`, strings.Join(items, ","))
}

func TestClientListRepos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/installation/repositories" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		checkHeaders(t, r, "ghs_l")
		q := r.URL.Query()
		if q.Get("per_page") != "50" {
			t.Errorf("per_page = %q", q.Get("per_page"))
		}
		switch q.Get("page") {
		case "1":
			repoPage(w, 50, func(i int) string {
				switch i {
				case 0:
					return "bad name"
				case 1:
					return "API"
				case 2:
					return "api"
				}
				return fmt.Sprintf("r%02d", i)
			})
		case "2":
			repoPage(w, 3, func(i int) string { return fmt.Sprintf("z%d", i) })
		default:
			t.Errorf("page = %q", q.Get("page"))
		}
	}))
	defer srv.Close()
	names, truncated, err := Client{BaseURL: srv.URL}.ListRepos(context.Background(), "ghs_l")
	if err != nil || truncated {
		t.Fatalf("err=%v truncated=%v", err, truncated)
	}
	if len(names) != 51 { // 50 - bad name - one of API/api + 3
		t.Fatalf("len = %d: %v", len(names), names)
	}
	apis := 0
	for _, n := range names {
		if n == "bad name" {
			t.Errorf("kept %q", n)
		}
		if strings.EqualFold(n, "api") {
			apis++
		}
	}
	if apis != 1 {
		t.Errorf("api entries = %d", apis)
	}
	if !sort.SliceIsSorted(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) }) {
		t.Errorf("not sorted: %v", names)
	}
}

func TestClientListReposTruncates(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		page := r.URL.Query().Get("page")
		repoPage(w, 50, func(i int) string { return fmt.Sprintf("r%s-%d", page, i) })
	}))
	defer srv.Close()
	names, truncated, err := Client{BaseURL: srv.URL}.ListRepos(context.Background(), "ghs_l")
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 20 || len(names) != MaxListedRepos || !truncated {
		t.Fatalf("requests=%d len=%d truncated=%v", n.Load(), len(names), truncated)
	}
}

func TestClientListReposNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, `{"message":"nope"}`)
	}))
	defer srv.Close()
	_, _, err := Client{BaseURL: srv.URL}.ListRepos(context.Background(), "t")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallURLShape(t *testing.T) {
	if got := InstallURL("cb-dev"); got != "https://github.com/apps/cb-dev/installations/new" {
		t.Errorf("InstallURL = %q", got)
	}
	for _, s := range []string{"CB", "a/b", "", "-a", strings.Repeat("a", 101)} {
		if got := InstallURL(s); got != "" {
			t.Errorf("InstallURL(%q) = %q", s, got)
		}
	}
	if !ValidInstallURL("https://github.com/apps/cb-dev/installations/new") {
		t.Error("good URL refused")
	}
	for _, u := range []string{
		"http://github.com/apps/x/installations/new",
		"https://github.com.evil/apps/x/installations/new",
		"https://github.com/apps/x/installations/new?x=1",
		"https://github.com/apps/x/installations/new#f",
		"https://github.com/apps/X/installations/new",
		"https://github.com/apps//installations/new",
		"javascript:alert(1)",
		"",
	} {
		if ValidInstallURL(u) {
			t.Errorf("ValidInstallURL(%q) = true", u)
		}
	}
}
