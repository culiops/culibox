package credtemplates

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// The golden file holds what Build made for sentry, grafana and atlassian
// before those tiles were built from a recipe (#448). It holds only example
// hosts and placeholder addresses: nothing in it is a secret.
var update = flag.Bool("update", false, "rewrite testdata/golden-448.json from the current Build")

const goldenFile = "testdata/golden-448.json"

type goldenIn struct {
	Name   string
	ID     string
	Fields map[string]string
	Label  string
	Prod   bool
}

// goldenCase is what one input made: the tokens, or the key of the field Build
// refused. The refusal's text is not recorded: it may change, the field may not.
type goldenCase struct {
	Tokens  []config.StaticToken `json:"tokens,omitempty"`
	Refused string               `json:"refused,omitempty"`
}

func goldenInputs() []goldenIn {
	var in []goldenIn
	// The atlassian recipe has kinds (#460): the old cases are the classic kind,
	// so they get kind=classic and the golden file changes by ATLASSIAN_SITE_URL
	// alone.
	add := func(name, id string, f map[string]string) {
		if id == "atlassian" {
			f["kind"] = "classic"
		}
		in = append(in, goldenIn{Name: name, ID: id, Fields: f})
	}
	for _, region := range []string{"us", "eu", "self"} {
		for _, u := range []string{"https://s.example.com", "https://s.example.com:8443/", "https://s.example.com/sub/", "http://x", ""} {
			add("sentry/"+region+"/"+u, "sentry", map[string]string{"region": region, "url": u})
		}
	}
	in = append(in,
		goldenIn{"sentry/labelled-prod", "sentry", map[string]string{"region": "eu"}, "Our Sentry", true},
		goldenIn{"grafana/labelled-prod", "grafana", map[string]string{"url": "https://g.grafana.net"}, "Our Grafana", true},
		goldenIn{"atlassian/labelled-prod", "atlassian", map[string]string{"url": "https://a.atlassian.net", "email": "a@b.c", "kind": "classic"}, "Our Jira", true})
	add("sentry/none", "sentry", map[string]string{})
	add("sentry/bad-region", "sentry", map[string]string{"region": "moon"})
	for _, u := range []string{"https://g.grafana.net", "https://g.grafana.net:8443/path/", "https://u:p@g.x", ""} {
		add("grafana/"+u, "grafana", map[string]string{"url": u})
	}
	for _, c := range []struct{ u, email string }{
		{"https://a.atlassian.net", "a@b.c"},
		{"https://a.atlassian.net/x", "a@b.c"},
		{"https://a.atlassian.net:444", "a@b.c"},
		{"https://a.atlassian.net", "bad"},
		{"https://a.atlassian.net", ""},
		{"", "a@b.c"},
	} {
		add("atlassian/"+c.u+"/"+c.email, "atlassian", map[string]string{"url": c.u, "email": c.email})
	}
	return in
}

// refusedField names the form field a refusal of Build is about. The prefix is
// the noun the old builders put before the reason.
func refusedField(err error) string {
	var fe *config.FieldError
	if errors.As(err, &fe) {
		return fe.Path
	}
	msg := err.Error()
	for prefix, key := range map[string]string{
		"region:": "region", "self-hosted URL:": "url", "stack URL:": "url",
		"site address:": "url", "email:": "email",
	} {
		if strings.HasPrefix(msg, prefix) {
			return key
		}
	}
	return "?" + msg
}

func runGolden() map[string]goldenCase {
	out := map[string]goldenCase{}
	for _, in := range goldenInputs() {
		toks, err := Build(in.ID, "tok", in.Label, in.Prod, in.Fields)
		if err != nil {
			out[in.Name] = goldenCase{Refused: refusedField(err)}
			continue
		}
		out[in.Name] = goldenCase{Tokens: toks}
	}
	return out
}

func readGolden() (map[string]goldenCase, error) {
	b, err := os.ReadFile(goldenFile)
	if err != nil {
		return nil, err
	}
	var want map[string]goldenCase
	return want, json.Unmarshal(b, &want)
}

func TestGolden448(t *testing.T) {
	got := runGolden()
	if *update {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenFile, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := readGolden()
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != len(got) {
		t.Fatalf("golden has %d cases, the table has %d", len(want), len(got))
	}
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("%s: not in the table", name)
			continue
		}
		wj, _ := json.Marshal(w)
		gj, _ := json.Marshal(g)
		if string(wj) != string(gj) {
			t.Errorf("%s:\n got  %s\n want %s", name, gj, wj)
		}
	}
}
