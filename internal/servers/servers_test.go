package servers

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

// testKey is a key of the right shape, made here so no literal looks like one.
func testKey(c string) string { return "cbs_" + strings.Repeat(c, 28) }

func TestCleanURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://PRD.example.com:9443/": "https://prd.example.com:9443",
		"https://a.example.com:443":     "https://a.example.com",
		"HTTPS://a.example.com":         "https://a.example.com",
		"https://pc-1":                  "https://pc-1",
		"http://127.0.0.1:8899":         "http://127.0.0.1:8899",
		"http://127.0.0.1:80":           "http://127.0.0.1",
		"http://localhost:8899":         "http://localhost:8899",
		"http://100.64.0.7:9000":        "http://100.64.0.7:9000",
		"http://100.127.255.254":        "http://100.127.255.254",
		"http://192.168.1.5:9000":       "http://192.168.1.5:9000",
		"http://169.254.3.4":            "http://169.254.3.4",
		"http://[::1]:8899":             "http://[::1]:8899",
		"http://[FD7A:0::1]:9000":       "http://[fd7a::1]:9000",
		"https://8.8.8.8":               "https://8.8.8.8",
	} {
		got, err := CleanURL(in)
		if err != nil || got != want {
			t.Errorf("CleanURL(%q) = %q, %v; want %q", in, got, err, want)
		}
		if again, err := CleanURL(got); err != nil || again != got {
			t.Errorf("CleanURL(%q) is not stable: %q, %v", got, again, err)
		}
	}
	for _, in := range []string{"http://example.com", "http://8.8.8.8", "http://100.128.0.1", "http://100.63.0.1", "http://[2001:db8::1]",
		"https://u:p@example.com", "https://@example.com", "https://example.com/x", "https://example.com//", "https://example.com?x=1",
		"https://example.com?", "https://example.com#x", "https://example.com#", "javascript:alert(1)", "//example.com", "", "https://",
		"https:example.com", "ftp://example.com", "https://exa mple.com", "https://example.com:0", "https://example.com:99999",
		"https://example.com:https", "https://example.com\\@evil", "https://example.com.", "https://-a.example.com", "https://ex\u00e4mple.com",
		"http://localhost.example.com", "http://[fe80::1%25eth0]", "http://0.0.0.0:8899", " https://example.com", "https://example.com\n",
		"https://" + strings.Repeat("a", 254)} {
		if got, err := CleanURL(in); !errors.Is(err, ErrRefused) || got != "" {
			t.Errorf("CleanURL(%q) = %q, %v; want ErrRefused", in, got, err)
		}
	}
}

func TestAddRemove(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	s := NewService(dir, nil, func() time.Time { return at })
	if l, err := s.List(); err != nil || l == nil || len(l) != 0 {
		t.Fatalf("at first: %v, %v", l, err)
	}
	a, err := s.Add("https://PRD.example.com/", testKey("a"), "  prd\x00-3\n"+strings.Repeat("x", 60), "#b45309")
	if err != nil {
		t.Fatal(err)
	}
	if a.URL != "https://prd.example.com" || a.ID == "" || a.Key != testKey("a") || a.Color != "#b45309" || !a.Added.Equal(at) {
		t.Fatalf("added %+v", a)
	}
	if n := []rune(a.Name); len(n) != 40 || !strings.HasPrefix(a.Name, "prd-3x") {
		t.Fatalf("name %q", a.Name)
	}
	b, err := s.Add("http://127.0.0.1:18902", testKey("b"), "", "red;x")
	if err != nil || b.Color != "" || b.ID == a.ID {
		t.Fatalf("%+v, %v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, FileName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, %v", fi, err)
	}
	if _, err := s.Add("https://prd.example.com:443", testKey("c"), "again", ""); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("the same address again: %v", err)
	}
	for _, k := range []string{"", testKey("a") + "a", testKey("a")[:31], "abx_" + strings.Repeat("a", 28), "cbs_" + strings.Repeat("-", 28), testKey("a") + "\n"} {
		if _, err := s.Add("https://k.example.com", k, "", ""); !errors.Is(err, ErrRefused) {
			t.Errorf("a key of %d characters: %v", len(k), err)
		} else if k != "" && strings.Contains(err.Error(), k) {
			t.Error("the error holds the key")
		}
	}
	if _, err := s.Add("http://example.com", testKey("a"), "", ""); !errors.Is(err, ErrRefused) {
		t.Fatalf("a refused address: %v", err)
	}
	// One key is one machine: the same key at another address is the same machine again.
	if _, err := s.Add("https://other.example.com", testKey("a"), "", ""); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("the same key at another address: %v", err)
	}
	for i := range 8 {
		if _, err := s.Add(fmt.Sprintf("https://h%d.example.com", i), testKey(fmt.Sprint(i)), "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Add("https://eleventh.example.com", testKey("e"), "", ""); !errors.Is(err, ErrCap) {
		t.Fatalf("the 11th: %v", err)
	}
	if err := s.Remove("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if err := s.Remove(b.ID); err != nil {
		t.Fatal(err)
	}
	l, err := NewService(dir, nil, nil).List() // as after a restart
	if err != nil || len(l) != 9 || l[0].ID != a.ID || l[0].Key != a.Key || l[1].URL != "https://h0.example.com" || l[8].URL != "https://h7.example.com" {
		t.Fatalf("reopened: %+v, %v", l, err)
	}
}

func TestDamagedAndNewerFile(t *testing.T) {
	row := func(id, url, key string) string {
		return fmt.Sprintf(`{"id":%q,"url":%q,"key":%q,"name":"n","color":"","added":"2026-12-29T00:00:00Z"}`, id, url, key)
	}
	file := func(rows ...string) string { return `{"version":1,"servers":[` + strings.Join(rows, ",") + `]}` }
	good := row("i1", "https://a.example.com", testKey("a"))
	for name, c := range map[string]struct {
		body  string
		newer bool
	}{
		"not JSON":        {"{", false},
		"no version":      {`{"servers":[]}`, false},
		"an address":      {file(row("i1", "http://example.com", testKey("a"))), false},
		"not normal":      {file(row("i1", "https://A.example.com/", testKey("a"))), false},
		"a key":           {file(row("i1", "https://a.example.com", "nope")), false},
		"no id":           {file(row("", "https://a.example.com", testKey("a"))), false},
		"the id twice":    {file(good, row("i1", "https://b.example.com", testKey("b"))), false},
		"the address too": {file(good, row("i2", "https://a.example.com", testKey("b"))), false},
		"a newer one":     {`{"version":2,"servers":{"changed":"shape"}}`, true},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, FileName)
		if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		s := NewService(dir, nil, nil)
		_, e1 := s.List()
		_, e2 := s.Add("https://z.example.com", testKey("z"), "", "")
		e3 := s.Remove("i1")
		for _, err := range []error{e1, e2, e3} {
			if !errors.Is(err, ErrCorrupt) || errors.Is(err, datacompat.ErrNewer) != c.newer {
				t.Errorf("%s: %v", name, err)
			}
			if err != nil && strings.Contains(err.Error(), testKey("a")) {
				t.Errorf("%s: the error holds a key", name)
			}
		}
		if b, _ := os.ReadFile(p); string(b) != c.body {
			t.Errorf("%s: the file was rewritten", name)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(file(good)), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := NewService(dir, nil, nil).List(); err != nil || len(l) != 1 {
		t.Fatalf("a good file: %+v, %v", l, err)
	}
}

func TestAuditFirst(t *testing.T) {
	dir := t.TempDir()
	var rows []string
	var fail error
	s := NewService(dir, func(action, url string) error {
		if fail != nil {
			return fail
		}
		rows = append(rows, action+" "+url)
		return nil
	}, nil)
	a, err := s.Add("https://a.example.com", testKey("a"), "a", "")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, FileName))
	fail = errors.New("no audit")
	if _, err := s.Add("https://b.example.com", testKey("b"), "b", ""); !errors.Is(err, fail) {
		t.Fatalf("add: %v", err)
	}
	if err := s.Remove(a.ID); !errors.Is(err, fail) {
		t.Fatalf("remove: %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, FileName)); string(after) != string(before) {
		t.Fatal("the file changed although the audit failed")
	}
	fail = nil
	if err := s.Remove(a.ID); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rows, "|"); got != "added https://a.example.com|removed https://a.example.com" {
		t.Fatalf("audit %q", got) // the address and nothing else: never the key
	}
}

func TestRename(t *testing.T) {
	dir := t.TempDir()
	var rows []string
	var auditErr error
	s := NewService(dir, func(action, url string) error {
		if auditErr == nil {
			rows = append(rows, action+" "+url)
		}
		return auditErr
	}, nil)
	a, err := s.Add("https://prd.example.com", testKey("a"), "PROD", "#b45309")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Add("https://lab.example.com", testKey("b"), "lab", "")
	if err != nil {
		t.Fatal(err)
	}
	rows = nil
	// label is a's label; nothing else of the two rows may have changed.
	label := func() string {
		t.Helper()
		l, err := s.List()
		if err != nil || len(l) != 2 {
			t.Fatalf("%v, %d rows", err, len(l))
		}
		got := l[0].Label
		l[0].Label = ""
		for i, want := range []Server{a, b} {
			if !l[i].Added.Equal(want.Added) {
				t.Fatalf("row %d: added %v, want %v", i, l[i].Added, want.Added)
			}
			l[i].Added = want.Added
			if l[i] != want {
				t.Fatalf("row %d changed: %+v", i, l[i])
			}
		}
		return got
	}
	for in, want := range map[string]string{
		"prd-3":                      "prd-3",
		"  prd\x00-3\u202e\n":        "prd-3",
		strings.Repeat("\u00e9", 60): strings.Repeat("\u00e9", 40),
		"":                           "",
	} {
		if err := s.Rename(a.ID, in); err != nil || label() != want {
			t.Errorf("Rename(%q): %v, label %q, want %q", in, err, label(), want)
		}
	}

	if err := s.Rename(a.ID, "prd-3"); err != nil {
		t.Fatal(err)
	}
	rows = nil
	if err := s.Rename(a.ID, " prd-3 "); err != nil || len(rows) != 0 {
		t.Errorf("the name it has already: %v, audit rows %v", err, rows)
	}
	if err := s.Rename(a.ID, "Paris"); err != nil || !slices.Equal(rows, []string{"renamed https://prd.example.com"}) {
		t.Errorf("%v, audit rows %v", err, rows)
	}
	if err := s.Rename("nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown id: %v", err)
	}
	auditErr = errors.New("disk full")
	if err := s.Rename(a.ID, "x"); !errors.Is(err, auditErr) || label() != "Paris" {
		t.Errorf("without an audit row: %v, label %q", err, label())
	}
}

// A file edited by hand can hold any label, and an older CuliBox writes none.
func TestLabelInFile(t *testing.T) {
	dir := t.TempDir()
	s := NewService(dir, nil, nil)
	if _, err := s.Add("https://prd.example.com", testKey("a"), "PROD", ""); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"label"`) {
		t.Error("a server that was never renamed has a label in the file")
	}
	b = []byte(strings.Replace(string(b), `"name":"PROD"`, `"name":"PROD","label":" a\u0007b "`, 1))
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(); err != nil || len(l) != 1 || l[0].Label != "ab" {
		t.Fatalf("%v, %d rows", err, len(l))
	}
}
