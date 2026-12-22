package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func toolSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// goodTool is a release tool as an added entry can hold it: every field but the
// shipped-only ones, with two programs and both processors.
func goodTool() ToolSpec {
	return ToolSpec{
		Version: "1.2.3",
		Files: []ToolFile{
			{Arch: "amd64", URL: "https://example.com/v1.2.3/tool_amd64.tar.gz", SHA256: toolSum("amd64"), Size: 10, Format: "tar.gz", Strip: 1},
			{Arch: "arm64", URL: "https://example.com:443/v1.2.3/tool_arm64.tar.xz", SHA256: toolSum("arm64"), Size: 11, Format: "tar.xz", Strip: 2},
		},
		Programs: []ToolProgram{
			{Name: "tool", Path: "bin/tool"},
			{Name: "Tool-ctl_2.0+x", Path: "tool ctl"},
		},
		Published: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Hosts:     []string{"registry.example.com", "api.example.com"},
	}
}

func TestToolSpecValidate(t *testing.T) {
	url := func(u string) func(*ToolSpec) { return func(s *ToolSpec) { s.Files[0].URL = u } }
	sum := func(h string) func(*ToolSpec) { return func(s *ToolSpec) { s.Files[0].SHA256 = h } }
	path := func(p string) func(*ToolSpec) { return func(s *ToolSpec) { s.Programs[0].Path = p } }
	name := func(n string) func(*ToolSpec) { return func(s *ToolSpec) { s.Programs[0].Name = n } }
	host := func(h string) func(*ToolSpec) { return func(s *ToolSpec) { s.Hosts = []string{h} } }
	exclude := func(e ...string) func(*ToolSpec) { return func(s *ToolSpec) { s.Exclude = e } }

	cases := []struct {
		what   string
		origin string // "" is OriginAdded
		change func(*ToolSpec)
		want   string // a part of the error; "" means valid
	}{
		{what: "good release entry", change: func(*ToolSpec) {}},
		{what: "good shipped entry", origin: OriginShipped, change: func(s *ToolSpec) {
			s.Notice, s.Env = "no_signin", "gcloud"
			s.Exclude = []string{"a-sdk/platform/bundled_1.0", "b", "c", "d"}
		}},
		{what: "zip without a strip", change: func(s *ToolSpec) { s.Files[0].Format, s.Files[0].Strip = "zip", 0 }},
		{what: "bare file", change: func(s *ToolSpec) { s.Files[0].Format, s.Files[0].Strip = "bare", 0 }},
		{what: "no published time, no hosts", change: func(s *ToolSpec) { s.Published, s.Hosts = time.Time{}, nil }},
		{what: "unknown origin is not shipped", origin: "other", change: exclude("a"), want: "shipped"},

		{what: "no version", change: func(s *ToolSpec) { s.Version = "" }, want: "version"},
		{what: "version of two lines", change: func(s *ToolSpec) { s.Version = "1\n2" }, want: "version"},
		{what: "version too long", change: func(s *ToolSpec) { s.Version = strings.Repeat("1", 65) }, want: "version"},

		{what: "no files", change: func(s *ToolSpec) { s.Files = nil }, want: "file"},
		{what: "unknown processor", change: func(s *ToolSpec) { s.Files[0].Arch = "386" }, want: "processor"},
		{what: "two amd64 files", change: func(s *ToolSpec) { s.Files[1].Arch = "amd64" }, want: "two files"},

		{what: "http URL", change: url("http://example.com/t"), want: "https"},
		{what: "URL with user info", change: url("https://someone@example.com/t"), want: "https"},
		{what: "URL with a query", change: url("https://example.com/t?a=1"), want: "https"},
		{what: "URL with an empty query", change: url("https://example.com/t?"), want: "https"},
		{what: "port 8443", change: url("https://example.com:8443/t"), want: "https"},
		{what: "URL with no host", change: url("https:///t"), want: "https"},
		{what: "URL with a port only", change: url("https://:443/t"), want: "https"},
		{what: "not a URL", change: url("https://exa mple.com/t"), want: "https"},

		{what: "sha256 of 63 characters", change: sum(toolSum("x")[1:]), want: "sha256"},
		{what: "uppercase sha256", change: sum(strings.ToUpper(toolSum("x"))), want: "sha256"},
		{what: "no size", change: func(s *ToolSpec) { s.Files[0].Size = 0 }, want: "size"},
		{what: "unknown format", change: func(s *ToolSpec) { s.Files[0].Format = "tar.bz2" }, want: "format"},
		{what: "strip 3", change: func(s *ToolSpec) { s.Files[0].Strip = 3 }, want: "strip"},
		{what: "negative strip", change: func(s *ToolSpec) { s.Files[0].Strip = -1 }, want: "strip"},
		{what: "strip on a zip", change: func(s *ToolSpec) { s.Files[0].Format = "zip" }, want: "strip"},
		{what: "strip on a bare file", change: func(s *ToolSpec) { s.Files[0].Format = "bare" }, want: "strip"},

		{what: "no programs", change: func(s *ToolSpec) { s.Programs = nil }, want: "program"},
		{what: "program path with ..", change: path("bin/../../t"), want: "path"},
		{what: "program path ..", change: path(".."), want: "path"},
		{what: "absolute program path", change: path("/bin/t"), want: "path"},
		{what: "program path is the folder", change: path("."), want: "path"},
		{what: "no program path", change: path(""), want: "path"},
		{what: "program path not clean", change: path("bin//t"), want: "path"},
		{what: "program path with a control character", change: path("bin/t\nx"), want: "path"},
		{what: "program path too long", change: path(strings.Repeat("a", 1025)), want: "path"},
		{what: "program name with /", change: name("a/b"), want: "name"},
		{what: "program name with :", change: name("a:b"), want: "name"},
		{what: "program name with a leading dash", change: name("-a"), want: "name"},
		{what: "program name of 65 characters", change: name(strings.Repeat("a", 65)), want: "name"},
		{what: "two programs of one name", change: func(s *ToolSpec) { s.Programs[1].Name = "tool" }, want: "twice"},
		{what: "two names differing in capitals", change: func(s *ToolSpec) { s.Programs[1].Name = "TOOL" }, want: "twice"},

		{what: "host that is a URL", change: host("https://example.com"), want: "host"},
		{what: "wildcard host", change: host("*.example.com"), want: "host"},
		{what: "address as a host", change: host("100.64.0.1"), want: "host"},
		{what: "host not in normal form", change: host("Example.com."), want: "host"},

		{what: "added entry with notice", change: func(s *ToolSpec) { s.Notice = "no_signin" }, want: "shipped"},
		{what: "added entry with env", change: func(s *ToolSpec) { s.Env = "gcloud" }, want: "shipped"},
		{what: "added entry with exclude", change: exclude("a"), want: "shipped"},
		{what: "unknown notice", origin: OriginShipped, change: func(s *ToolSpec) { s.Notice = "other" }, want: "notice"},
		{what: "unknown env", origin: OriginShipped, change: func(s *ToolSpec) { s.Env = "other" }, want: "env"},

		{what: "absolute exclude", origin: OriginShipped, change: exclude("/a"), want: "exclude"},
		{what: "exclude with ..", origin: OriginShipped, change: exclude("a/../b"), want: "exclude"},
		{what: "exclude with *", origin: OriginShipped, change: exclude("a/*"), want: "exclude"},
		{what: "exclude with a space", origin: OriginShipped, change: exclude("a b"), want: "exclude"},
		{what: "exclude of two lines", origin: OriginShipped, change: exclude("a\nb"), want: "exclude"},
		{what: "exclude with a leading dash", origin: OriginShipped, change: exclude("-a"), want: "exclude"},
		{what: "exclude not clean", origin: OriginShipped, change: exclude("a/"), want: "exclude"},
		{what: "exclude of the whole archive", origin: OriginShipped, change: exclude("."), want: "exclude"},
		{what: "empty exclude", origin: OriginShipped, change: exclude(""), want: "exclude"},
		{what: "five excludes", origin: OriginShipped, change: exclude("a", "b", "c", "d", "e"), want: "exclude"},
		{what: "exclude on a zip", origin: OriginShipped, change: func(s *ToolSpec) {
			s.Exclude = []string{"a"}
			s.Files[1].Format, s.Files[1].Strip = "zip", 0
		}, want: "tar"},
		{what: "exclude on a bare file", origin: OriginShipped, change: func(s *ToolSpec) {
			s.Exclude = []string{"a"}
			s.Files[0].Format, s.Files[0].Strip = "bare", 0
		}, want: "tar"},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			s := goodTool()
			c.change(&s)
			origin := c.origin
			if origin == "" {
				origin = OriginAdded
			}
			err := s.validate(origin)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("validate: %v", err)
			case c.want != "" && err == nil:
				t.Fatal("validate accepted it")
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Fatalf("validate: %v, want an error naming %q", err, c.want)
			}
		})
	}
}

// The names are what library.json holds, so a rename would lose stored entries.
func TestToolSpecJSONNames(t *testing.T) {
	s := goodTool()
	s.Files, s.Programs, s.Hosts = s.Files[:1], s.Programs[:1], s.Hosts[:1]
	s.Notice, s.Env, s.Exclude = "no_signin", "gcloud", []string{"a"}
	got, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":"1.2.3",` +
		`"files":[{"arch":"amd64","url":"https://example.com/v1.2.3/tool_amd64.tar.gz","sha256":"` + toolSum("amd64") + `","size":10,"format":"tar.gz","strip":1}],` +
		`"programs":[{"name":"tool","path":"bin/tool"}],` +
		`"published":"2026-01-02T03:04:05Z","hosts":["registry.example.com"],` +
		`"notice":"no_signin","env":"gcloud","exclude":["a"]}`
	if string(got) != want {
		t.Errorf("JSON:\n got %s\nwant %s", got, want)
	}
	s.Published, s.Hosts, s.Notice, s.Env, s.Exclude, s.Files[0].Strip = time.Time{}, nil, "", "", nil, 0
	got, err = json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"published", "hosts", "notice", "env", "exclude", "strip"} {
		if strings.Contains(string(got), `"`+k+`"`) {
			t.Errorf("an unset %s is written: %s", k, got)
		}
	}
}

func TestToolSpecCloneIsDeep(t *testing.T) {
	full := func() ToolSpec {
		s := goodTool()
		s.Exclude = []string{"a"}
		return s
	}
	orig := full()
	c := orig.clone()
	if !reflect.DeepEqual(c, orig) {
		t.Fatalf("clone differs: %+v", c)
	}
	// Every slice field, also one added later, must have its own array.
	ov, cv := reflect.ValueOf(orig), reflect.ValueOf(c)
	for i := range ov.NumField() {
		if f := ov.Field(i); f.Kind() == reflect.Slice {
			switch name := ov.Type().Field(i).Name; {
			case f.Len() == 0:
				t.Errorf("fill %s in this test", name)
			case f.Pointer() == cv.Field(i).Pointer():
				t.Errorf("clone shares %s", name)
			}
		}
	}
	c.Files[0].URL, c.Programs[0].Name, c.Hosts[0], c.Exclude[0] = "x", "x", "x", "x"
	if !reflect.DeepEqual(orig, full()) {
		t.Errorf("changing the clone changed the original: %+v", orig)
	}
	if z := (ToolSpec{}).clone(); !reflect.DeepEqual(z, ToolSpec{}) {
		t.Errorf("clone of the zero value: %+v", z)
	}
}
