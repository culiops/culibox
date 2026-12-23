package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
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

func toolHosts(n int) (hosts []string) {
	for i := range n {
		hosts = append(hosts, fmt.Sprintf("h%d.example.com", i))
	}
	return hosts
}

func toolPrograms(n int) (programs []ToolProgram) {
	for i := range n {
		programs = append(programs, ToolProgram{Name: fmt.Sprintf("p%d", i), Path: "bin/p"})
	}
	return programs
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
		{what: "version with a format character", change: func(s *ToolSpec) { s.Version = "1\u200b2" }, want: "version"},
		{what: "version with a line separator", change: func(s *ToolSpec) { s.Version = "1\u20282" }, want: "version"},
		{what: "version with a paragraph separator", change: func(s *ToolSpec) { s.Version = "1\u20292" }, want: "version"},
		{what: "version with a replacement character", change: func(s *ToolSpec) { s.Version = "1\ufffd" }, want: "version"},
		{what: "version that is not UTF-8", change: func(s *ToolSpec) { s.Version = "1\xff" }, want: "version"},
		{what: "version of spaces only", change: func(s *ToolSpec) { s.Version = " \u00a0 " }, want: "version"},
		{what: "version with a space inside", change: func(s *ToolSpec) { s.Version = "2 beta" }},

		{what: "no files", change: func(s *ToolSpec) { s.Files = nil }, want: "file"},
		{what: "unknown processor", change: func(s *ToolSpec) { s.Files[0].Arch = "386" }, want: "files[0].arch is not a processor"},
		{what: "two amd64 files", change: func(s *ToolSpec) { s.Files[1].Arch = "amd64" }, want: "files[1].arch: two files for amd64"},

		{what: "http URL", change: url("http://example.com/t"), want: "files[0].url (amd64)"},
		{what: "URL with user info", change: url("https://someone@example.com/t"), want: "files[0].url (amd64)"},
		{what: "URL with a query", change: url("https://example.com/t?a=1"), want: "files[0].url (amd64)"},
		{what: "URL with an empty query", change: url("https://example.com/t?"), want: "files[0].url (amd64)"},
		{what: "port 8443", change: url("https://example.com:8443/t"), want: "files[0].url (amd64)"},
		{what: "URL with no host", change: url("https:///t"), want: "files[0].url (amd64)"},
		{what: "URL with a port only", change: url("https://:443/t"), want: "files[0].url (amd64)"},
		{what: "not a URL", change: url("https://exa mple.com/t"), want: "files[0].url (amd64)"},
		{what: "URL with a fragment", change: url("https://example.com/t#a"), want: "files[0].url (amd64)"},
		{what: "URL with an empty fragment", change: url("https://example.com/t#"), want: "files[0].url (amd64)"},
		{what: "URL with an address as its host", change: url("https://100.64.0.1/t"), want: "files[0].url (amd64)"},
		{what: "URL with an IPv6 host", change: url("https://[::1]/t"), want: "files[0].url (amd64)"},
		{what: "URL with a one-label host", change: url("https://localhost/t"), want: "files[0].url (amd64)"},
		{what: "URL with an empty label", change: url("https://example..com/t"), want: "files[0].url (amd64)"},
		{what: "URL with a host that is not ASCII", change: url("https://ex\u00e4mple.com/t"), want: "files[0].url (amd64)"},
		{what: "URL with a trailing dot", change: url("https://example.com./t"), want: "files[0].url (amd64)"},
		{what: "URL with an escaped #", change: url("https://example.com/t%23a")},
		{what: "URL of 2048 bytes", change: url("https://example.com/" + strings.Repeat("a", 2028))},
		{what: "URL of 2049 bytes", change: url("https://example.com/" + strings.Repeat("a", 2029)), want: "files[0].url (amd64)"},
		{what: "second file names its processor", change: func(s *ToolSpec) { s.Files[1].Size = 0 }, want: "files[1].size (arm64)"},

		{what: "sha256 of 63 characters", change: sum(toolSum("x")[1:]), want: "sha256"},
		{what: "uppercase sha256", change: sum(strings.ToUpper(toolSum("x"))), want: "sha256"},
		{what: "no size", change: func(s *ToolSpec) { s.Files[0].Size = 0 }, want: "size"},
		{what: "unknown format", change: func(s *ToolSpec) { s.Files[0].Format = "tar.bz2" }, want: "format"},
		{what: "strip 3", change: func(s *ToolSpec) { s.Files[0].Strip = 3 }, want: "strip"},
		{what: "negative strip", change: func(s *ToolSpec) { s.Files[0].Strip = -1 }, want: "strip"},
		{what: "strip on a zip", change: func(s *ToolSpec) { s.Files[0].Format = "zip" }, want: "strip"},
		{what: "strip on a bare file", change: func(s *ToolSpec) { s.Files[0].Format = "bare" }, want: "strip"},

		{what: "no programs", change: func(s *ToolSpec) { s.Programs = nil }, want: "program"},
		{what: "program path with ..", change: path("bin/../../t"), want: "programs[0].path"},
		{what: "program path ..", change: path(".."), want: "programs[0].path"},
		{what: "absolute program path", change: path("/bin/t"), want: "programs[0].path"},
		{what: "program path is the folder", change: path("."), want: "programs[0].path"},
		{what: "no program path", change: path(""), want: "programs[0].path"},
		{what: "program path not clean", change: path("bin//t"), want: "programs[0].path"},
		{what: "program path with a control character", change: path("bin/t\nx"), want: "programs[0].path"},
		{what: "program path too long", change: path(strings.Repeat("a", 1025)), want: "programs[0].path"},
		{what: "program name with /", change: name("a/b"), want: "programs[0].name"},
		{what: "program name with :", change: name("a:b"), want: "programs[0].name"},
		{what: "program name with a leading dash", change: name("-a"), want: "programs[0].name"},
		{what: "program name of 65 characters", change: name(strings.Repeat("a", 65)), want: "programs[0].name"},
		{what: "two programs of one name", change: func(s *ToolSpec) { s.Programs[1].Name = "tool" }, want: "twice"},
		{what: "two names differing in capitals", change: func(s *ToolSpec) { s.Programs[1].Name = "TOOL" }, want: "twice"},

		{what: "host that is a URL", change: host("https://example.com"), want: "hosts[0]"},
		{what: "wildcard host", change: host("*.example.com"), want: "hosts[0]"},
		{what: "address as a host", change: host("100.64.0.1"), want: "hosts[0]"},
		{what: "host not in normal form", change: host("Example.com."), want: "hosts[0]"},
		{what: "the same host twice", change: func(s *ToolSpec) { s.Hosts = []string{"a.example.com", "a.example.com"} }, want: "hosts[1]"},
		{what: "32 hosts", change: func(s *ToolSpec) { s.Hosts = toolHosts(32) }},
		{what: "33 hosts", change: func(s *ToolSpec) { s.Hosts = toolHosts(33) }, want: "32 hosts"},
		{what: "64 programs", change: func(s *ToolSpec) { s.Programs = toolPrograms(64) }},
		{what: "65 programs", change: func(s *ToolSpec) { s.Programs = toolPrograms(65) }, want: "64 programs"},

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

// stringLeaves calls f for every string at any depth of v, with where it is.
func stringLeaves(v reflect.Value, at string, f func(at string, leaf reflect.Value)) {
	switch v.Kind() {
	case reflect.String:
		f(at, v)
	case reflect.Slice:
		for i := range v.Len() {
			stringLeaves(v.Index(i), fmt.Sprintf("%s[%d]", at, i), f)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			stringLeaves(v.Field(i), strings.TrimPrefix(at+"."+name, "."), f)
		}
	}
}

// A refused value can be an address with a password or a signed query, and the
// error goes to logs and screens. So an error names the field, never the value.
func TestToolSpecErrorsHoldNoValue(t *testing.T) {
	const bad = "https://u:p@example.com/x?sig=1"
	full := func() ToolSpec {
		s := goodTool()
		s.Notice, s.Env, s.Exclude = "no_signin", "gcloud", []string{"a"}
		return s
	}
	var fields []string
	stringLeaves(reflect.ValueOf(full()), "", func(at string, _ reflect.Value) { fields = append(fields, at) })
	if len(fields) < 16 {
		t.Fatalf("only %d string fields found: %v", len(fields), fields)
	}
	for _, field := range fields {
		s := full()
		value := bad
		if field == "version" {
			value += "\n" // an address is a legal version, so make it refused
		}
		stringLeaves(reflect.ValueOf(&s).Elem(), "", func(at string, leaf reflect.Value) {
			if at == field {
				leaf.SetString(value)
			}
		})
		err := s.validate(OriginShipped)
		if err == nil {
			t.Errorf("%s: accepted", field)
			continue
		}
		for _, part := range []string{"://", "sig=", "u:p"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("%s: the error repeats the value: %v", field, err)
				break
			}
		}
		if !strings.Contains(err.Error(), field) {
			t.Errorf("%s: the error does not name the field: %v", field, err)
		}
	}
}

// shallow lists what b still shares with a, at any depth, and what a leaves
// empty, since an empty field proves nothing.
func shallow(a, b reflect.Value, at string) (problems []string) {
	switch a.Kind() {
	case reflect.Slice, reflect.Map:
		if a.Len() == 0 {
			return []string{"fill " + at}
		}
		if a.Pointer() == b.Pointer() {
			return []string{"shared " + at}
		}
		if a.Kind() == reflect.Map {
			for _, k := range a.MapKeys() {
				problems = append(problems, shallow(a.MapIndex(k), b.MapIndex(k), fmt.Sprintf("%s[%v]", at, k))...)
			}
			return problems
		}
		for i := range a.Len() {
			problems = append(problems, shallow(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", at, i))...)
		}
	case reflect.Pointer:
		if a.IsNil() {
			return []string{"fill " + at}
		}
		if a.Pointer() == b.Pointer() {
			return []string{"shared " + at}
		}
		return shallow(a.Elem(), b.Elem(), at)
	case reflect.Struct:
		// A time's location is shared by design and never written to.
		if a.Type() == reflect.TypeFor[time.Time]() {
			return nil
		}
		for i := range a.NumField() {
			problems = append(problems, shallow(a.Field(i), b.Field(i), at+"."+a.Type().Field(i).Name)...)
		}
	}
	return problems
}

func TestShallowSeesNesting(t *testing.T) {
	type inner struct {
		P *int
		M map[string][]int
		S []int
	}
	n := 1
	a := []inner{{P: &n, M: map[string][]int{"k": {1}}}}
	got := shallow(reflect.ValueOf(a), reflect.ValueOf(slices.Clone(a)), "v")
	want := []string{"shared v[0].P", "shared v[0].M", "fill v[0].S"}
	if !slices.Equal(got, want) {
		t.Fatalf("shallow = %v, want %v", got, want)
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
	// Every field at any depth, also one added later.
	if p := shallow(reflect.ValueOf(orig), reflect.ValueOf(c), "ToolSpec"); len(p) > 0 {
		t.Errorf("clone is not deep: %v", p)
	}
	c.Files[0].URL, c.Programs[0].Name, c.Hosts[0], c.Exclude[0] = "x", "x", "x", "x"
	if !reflect.DeepEqual(orig, full()) {
		t.Errorf("changing the clone changed the original: %+v", orig)
	}
	if z := (ToolSpec{}).clone(); !reflect.DeepEqual(z, ToolSpec{}) {
		t.Errorf("clone of the zero value: %+v", z)
	}
}
