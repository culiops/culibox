package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

func mcpPick(name, token string) config.LibraryPick {
	p := config.LibraryPick{Kind: "mcp", Name: name}
	if token != "" {
		p.Tokens = []string{token}
	}
	return p
}

func tok(name, provider string, env ...string) config.StaticToken {
	return config.StaticToken{Name: name, Provider: provider, Env: env}
}

func noVersions(Kind, string, string) (string, error) { return "", errors.New("no") }

func argv(s bundle.LibServer) []string {
	var out []string
	switch a := s.Server["args"].(type) {
	case []string:
		out = a
	}
	return out
}

func TestResolveCredentialMatch(t *testing.T) {
	entries := Shipped()
	picks := []config.LibraryPick{mcpPick("grafana", "")}

	t.Run("no token", func(t *testing.T) {
		got := Resolve(entries, picks, nil, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 {
			t.Fatalf("mcp = %+v", got.MCP)
		}
		want := []bundle.Drop{{Kind: "mcp", Name: "grafana", Entry: "grafana", Code: bundle.CodeCredential, Provider: "Grafana", Reason: "needs a Grafana token"}}
		if !reflect.DeepEqual(got.Drops, want) {
			t.Fatalf("drops = %+v", got.Drops)
		}
	})
	t.Run("an Atlassian token takes an", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("atlassian", "")}, nil, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.Drops) != 1 || got.Drops[0].Reason != "needs an Atlassian token" || got.Drops[0].Provider != "Atlassian" {
			t.Fatalf("drops = %+v", got.Drops)
		}
	})
	t.Run("one token is used", func(t *testing.T) {
		got := Resolve(entries, picks, []config.StaticToken{tok("graf-prod", "grafana", "GRAFANA_URL")}, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.Drops) != 0 || len(got.MCP) != 1 {
			t.Fatalf("got %+v", got)
		}
		s := got.MCP[0]
		if s.Name != "grafana" || s.Probe != "mcp-grafana" {
			t.Fatalf("server = %+v", s)
		}
		if s.Server["type"] != "stdio" || s.Server["command"] != "agentbox-env" {
			t.Fatalf("server = %v", s.Server)
		}
		if want := []string{"graf-prod", "--", "mcp-grafana"}; !reflect.DeepEqual(argv(s), want) {
			t.Fatalf("args = %v, want %v", argv(s), want)
		}
	})
	t.Run("a token of another provider is ignored", func(t *testing.T) {
		got := Resolve(entries, picks, []config.StaticToken{tok("sentry-a", "sentry", "SENTRY_AUTH_TOKEN")}, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeCredential {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestResolveTokenChoice(t *testing.T) {
	entries := Shipped()
	two := []config.StaticToken{tok("s-a", "sentry", "SENTRY_AUTH_TOKEN"), tok("s-b", "sentry", "SENTRY_ACCESS_TOKEN"), tok("g", "grafana")}

	t.Run("no choice", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("sentry", "")}, two, noVersions, "agentbox-env", ResolveEnv{})
		want := []bundle.Drop{{Kind: "mcp", Name: "sentry", Entry: "sentry", Code: bundle.CodeTokenChoice, Provider: "Sentry", Reason: "choose which Sentry tokens it uses"}}
		if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, want) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("choice names one", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("sentry", "s-b")}, two, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.Drops) != 0 || len(got.MCP) != 1 || argv(got.MCP[0])[0] != "s-b" {
			t.Fatalf("got %+v", got)
		}
	})
	chooseAgain := []bundle.Drop{{Kind: "mcp", Name: "sentry", Entry: "sentry", Code: bundle.CodeTokenChoice, Provider: "Sentry", Reason: "choose which Sentry tokens it uses"}}
	t.Run("choice names an unbound token while two are bound: choose again", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("sentry", "gone")}, two, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, chooseAgain) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("choice names a token of another provider: choose again", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("sentry", "g")}, two, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, chooseAgain) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("one candidate and a stale choice is not silently used: choose again", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("sentry", "removed")}, two[:1], noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, chooseAgain) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a choice and no candidate at all is a credential drop", func(t *testing.T) {
		got := Resolve(entries, []config.LibraryPick{mcpPick("sentry", "removed")}, two[2:], noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeCredential || got.Drops[0].Reason != "needs a Sentry token" {
			t.Fatalf("got %+v", got)
		}
	})
}

// fakeSentry writes a sentry-mcp that prints the value of SENTRY_ACCESS_TOKEN
// and its arguments, and returns the directory to put on PATH.
func fakeSentry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	body := "#!/bin/sh\nprintf 'TOKEN=%s ARGS=%s\\n' \"$SENTRY_ACCESS_TOKEN\" \"$*\"\n"
	if err := os.WriteFile(filepath.Join(dir, "sentry-mcp"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runScript(t *testing.T, s bundle.LibServer, env []string, pathDir string) string {
	t.Helper()
	a := argv(s)
	// agentbox-env <token> -- <rest>: the rest is what the launcher execs.
	if len(a) < 3 || a[1] != "--" {
		t.Fatalf("args = %v", a)
	}
	cmd := exec.Command(a[2], a[3:]...)
	cmd.Env = append([]string{"PATH=" + pathDir + ":/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestResolveSentryOldAndNewTokens(t *testing.T) {
	dir := fakeSentry(t)
	for _, c := range []struct {
		name string
		tok  config.StaticToken
		env  string
	}{
		{"made by today's template (SENTRY_AUTH_TOKEN)", tok("sentry-old", "sentry", "SENTRY_AUTH_TOKEN", "SENTRY_URL"), "SENTRY_AUTH_TOKEN"},
		{"config.json style (SENTRY_ACCESS_TOKEN)", tok("sentry-new", "sentry", "SENTRY_ACCESS_TOKEN"), "SENTRY_ACCESS_TOKEN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Resolve(Shipped(), []config.LibraryPick{mcpPick("sentry", "")}, []config.StaticToken{c.tok}, noVersions, "agentbox-env", ResolveEnv{})
			if len(got.Drops) != 0 || len(got.MCP) != 1 {
				t.Fatalf("got %+v", got)
			}
			a := argv(got.MCP[0])
			if len(a) < 6 || a[0] != c.tok.Name || a[1] != "--" || a[2] != "/bin/sh" || a[3] != "-c" || a[5] != "sh" {
				t.Fatalf("not the /bin/sh launch: %v", a)
			}
			out := runScript(t, got.MCP[0], []string{c.env + "=s3cret-value", "SENTRY_URL=https://sentry.example.com"}, dir)
			if out != "TOKEN=s3cret-value ARGS=" {
				t.Fatalf("output = %q", out)
			}
		})
	}
	t.Run("both set: the wanted name wins", func(t *testing.T) {
		got := Resolve(Shipped(), []config.LibraryPick{mcpPick("sentry", "")}, []config.StaticToken{tok("s", "sentry", "SENTRY_AUTH_TOKEN")}, noVersions, "agentbox-env", ResolveEnv{})
		out := runScript(t, got.MCP[0], []string{"SENTRY_ACCESS_TOKEN=new", "SENTRY_AUTH_TOKEN=old"}, dir)
		if out != "TOKEN=new ARGS=" {
			t.Fatalf("output = %q", out)
		}
	})
}

func TestResolveHostOfMapping(t *testing.T) {
	e := Entry{Name: "hosty", Kind: KindMCP, Origin: OriginShipped,
		Source: Source{Type: "image", Command: "hosty-mcp", Args: []string{"--flag"}},
		Needs: Needs{Provider: "p", ProviderLabel: "P", Vars: []VarMap{
			{Want: "H_HOST", From: []string{"H_URL", "H_URL2"}, HostOf: true}}}}
	dir := t.TempDir()
	body := "#!/bin/sh\nprintf 'HOST=%s ARGS=%s\\n' \"$H_HOST\" \"$*\"\n"
	if err := os.WriteFile(filepath.Join(dir, "hosty-mcp"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("hosty", "")}, []config.StaticToken{tok("t", "p", "H_URL")}, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
	if out := runScript(t, got.MCP[0], []string{"H_URL=https://sentry.example.com/path/x"}, dir); out != "HOST=sentry.example.com ARGS=--flag" {
		t.Fatalf("output = %q", out)
	}
	if out := runScript(t, got.MCP[0], []string{"H_URL2=https://b.example.com", "H_HOST=explicit"}, dir); out != "HOST=explicit ARGS=--flag" {
		t.Fatalf("output = %q", out)
	}
}

func TestResolveArgsHoldNoValue(t *testing.T) {
	secret := "SUPERSECRETVALUE"
	toks := []config.StaticToken{tok("sentry-a", "sentry", "SENTRY_AUTH_TOKEN"), tok("graf", "grafana", "GRAFANA_URL"), tok("atl", "atlassian")}
	toks[0].Value = config.KeyRef{} // a value is never read here
	toks[1].ConfigEnv = map[string]string{"GRAFANA_URL": secret}
	got := Resolve(Shipped(), []config.LibraryPick{mcpPick("sentry", ""), mcpPick("grafana", ""), mcpPick("atlassian", ""), mcpPick("playwright", "")}, toks, noVersions, "agentbox-env", ResolveEnv{})
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), secret) {
		t.Fatalf("a value is in the result: %s", b)
	}
	if len(got.MCP) != 3 {
		t.Fatalf("mcp = %+v (playwright is in the image and adds no server)", got.MCP)
	}
	for _, s := range got.MCP {
		for _, a := range argv(s) {
			if strings.Contains(a, "=") && !strings.Contains(a, "${") {
				t.Fatalf("arg looks like an assignment: %q", a)
			}
		}
	}
}

func TestResolveUnknownPick(t *testing.T) {
	picks := []config.LibraryPick{{Kind: "mcp", Name: "gone"}, {Kind: "skill", Name: "missing"}}
	got := Resolve(Shipped(), picks, nil, noVersions, "agentbox-env", ResolveEnv{})
	want := []bundle.Drop{
		{Kind: "mcp", Name: "gone", Code: bundle.CodeNotInLibrary, Entry: "gone", Reason: "is not in the library"},
		{Kind: "skill", Name: "missing", Code: bundle.CodeNotInLibrary, Entry: "missing", Reason: "is not in the library"},
	}
	if !reflect.DeepEqual(got.Drops, want) || len(got.MCP) != 0 || len(got.Skills) != 0 {
		t.Fatalf("got %+v", got)
	}
	// a pick of the wrong kind is unknown too
	got = Resolve(Shipped(), []config.LibraryPick{{Kind: "skill", Name: "grafana"}}, nil, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeNotInLibrary || got.Drops[0].Kind != "skill" {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveRemoteServer(t *testing.T) {
	e := Entry{Name: "docs-kb", Kind: KindMCP, Origin: OriginAdded, Source: Source{Type: "url", URL: "https://kb.example.com/mcp"}}
	got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
	s := got.MCP[0]
	if s.Probe != "" || s.Name != "docs-kb" || !reflect.DeepEqual(s.Server, map[string]any{"type": "http", "url": "https://kb.example.com/mcp"}) {
		t.Fatalf("server = %+v", s)
	}
}

func TestResolveSkillCopy(t *testing.T) {
	commit := strings.Repeat("a", 40)
	e := Entry{Name: "tf-review", Kind: KindSkill, Origin: OriginAdded, Source: Source{Type: "git", Repo: "https://github.com/o/r"}, Version: Version{Commit: commit}}
	var asked [3]string
	vd := func(k Kind, n, c string) (string, error) {
		asked = [3]string{string(k), n, c}
		return "/data/library/x/files", nil
	}
	got := Resolve([]Entry{e}, []config.LibraryPick{{Kind: "skill", Name: "tf-review"}}, nil, vd, "agentbox-env", ResolveEnv{})
	if !reflect.DeepEqual(got.Skills, []SkillCopy{{Name: "tf-review", Dir: "/data/library/x/files"}}) || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
	if asked != [3]string{"skill", "tf-review", commit} {
		t.Fatalf("versionDir asked %v", asked)
	}
	// a missing version is left out as not available
	got = Resolve([]Entry{e}, []config.LibraryPick{{Kind: "skill", Name: "tf-review"}}, nil, noVersions, "agentbox-env", ResolveEnv{})
	want := []bundle.Drop{{Kind: "skill", Name: "tf-review", Entry: "tf-review", Code: bundle.CodeImage, Reason: "not available in this box"}}
	if len(got.Skills) != 0 || !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("got %+v", got)
	}
	got = Resolve([]Entry{e}, []config.LibraryPick{{Kind: "skill", Name: "tf-review"}}, nil, nil, "agentbox-env", ResolveEnv{})
	if len(got.Skills) != 0 || len(got.Drops) != 1 {
		t.Fatalf("nil versionDir: %+v", got)
	}
}

func TestSessionSetEmpty(t *testing.T) {
	if !(SessionSet{}).Empty() {
		t.Fatal("zero set is empty")
	}
	for _, s := range []SessionSet{{MCP: []bundle.LibServer{{}}}, {Skills: []SkillCopy{{}}}, {Drops: []bundle.Drop{{}}}} {
		if s.Empty() {
			t.Fatalf("%+v is not empty", s)
		}
	}
}

func TestResolveRefusesBadMappingNames(t *testing.T) {
	e := Entry{Name: "evil", Kind: KindMCP, Origin: OriginShipped,
		Source: Source{Type: "image", Command: "evil-mcp"},
		Needs:  Needs{Provider: "p", ProviderLabel: "P", Vars: []VarMap{{Want: "X; rm -rf /", From: []string{"A"}}}}}
	got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("evil", "")}, []config.StaticToken{tok("t", "p", "A")}, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeImage {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveTokenWithoutTheServersVariables(t *testing.T) {
	entries := Shipped()
	pick := []config.LibraryPick{mcpPick("sentry", "")}
	want := []bundle.Drop{{Kind: "mcp", Name: "sentry", Entry: "sentry", Code: bundle.CodeCredential, Provider: "Sentry", Reason: "needs a Sentry token"}}
	for name, tk := range map[string]config.StaticToken{
		"no variables":       tok("s", "sentry"),
		"unrelated variable": tok("s", "sentry", "SOMETHING_ELSE"),
	} {
		t.Run(name, func(t *testing.T) {
			got := Resolve(entries, pick, []config.StaticToken{tk}, noVersions, "agentbox-env", ResolveEnv{})
			if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, want) {
				t.Fatalf("got %+v", got)
			}
		})
	}
	t.Run("a name in config_env counts", func(t *testing.T) {
		tk := tok("s", "sentry")
		tk.ConfigEnv = map[string]string{"SENTRY_ACCESS_TOKEN": "x"}
		got := Resolve(entries, pick, []config.StaticToken{tk}, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 1 || len(got.Drops) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the wanted name itself counts, in env or config_env", func(t *testing.T) {
		e := Entry{Name: "wants", Kind: KindMCP, Origin: OriginShipped,
			Source: Source{Type: "image", Command: "wants-mcp"},
			Needs:  Needs{Provider: "p", ProviderLabel: "P", Vars: []VarMap{{Want: "W_TOKEN", From: []string{"W_OTHER"}}}}}
		picks := []config.LibraryPick{mcpPick("wants", "")}
		own := tok("t", "p", "W_TOKEN")
		cfg := tok("t", "p")
		cfg.ConfigEnv = map[string]string{"W_TOKEN": "x"}
		for name, tk := range map[string]config.StaticToken{"env": own, "config_env": cfg} {
			got := Resolve([]Entry{e}, picks, []config.StaticToken{tk}, noVersions, "agentbox-env", ResolveEnv{})
			if len(got.MCP) != 1 || len(got.Drops) != 0 {
				t.Fatalf("%s: got %+v", name, got)
			}
		}
		// An empty Want is no name: a token holding a variable called "" (or an
		// empty config_env key) does not satisfy a mapping through it.
		noWant := Entry{Name: "nowant", Kind: KindMCP, Origin: OriginShipped,
			Source: Source{Type: "image", Command: "nowant-mcp"},
			Needs:  Needs{Provider: "p", ProviderLabel: "P", Vars: []VarMap{{Want: "", From: []string{"W_OTHER"}}}}}
		blank := tok("t", "p", "")
		blank.ConfigEnv = map[string]string{"": "x"}
		if !tokenProvides(tok("t", "p", "W_OTHER"), noWant.Needs.Vars) || tokenProvides(blank, noWant.Needs.Vars) {
			t.Fatal("an empty Want must be skipped, the From names still count")
		}
		got := Resolve([]Entry{e}, picks, []config.StaticToken{tok("t", "p", "UNRELATED")}, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeCredential {
			t.Fatalf("unrelated: got %+v", got)
		}
	})
	t.Run("a template-made token passes", func(t *testing.T) {
		got := Resolve(entries, pick, []config.StaticToken{tok("s", "sentry", "SENTRY_AUTH_TOKEN")}, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 1 || len(got.Drops) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
}

// kbBearerEntry is an added remote server that needs the token entry kb-tok,
// sent to kb.example.com only.
func kbBearerEntry() Entry {
	return Entry{Name: "docs-kb", Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "url", URL: "https://kb.example.com/mcp"},
		Needs:  Needs{Hosts: []string{"kb.example.com"}, Auth: AuthBearer, Token: "kb-tok"},
		Added:  &Added{At: time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC), By: "web"}}
}

// kbBearerTok is a token entry whose value lives in the store and which may go to
// hosts.
func kbBearerTok(name string, egress ...config.TokenEgress) config.StaticToken {
	return config.StaticToken{Name: name, Value: config.KeyRef{Type: "store", ID: "v-" + name},
		Env: []string{"KB_TOKEN"}, Egress: egress}
}

// kbResolveEnv is a running broker over tokens, with the store locked or not.
func kbResolveEnv(locked bool, tokens ...config.StaticToken) ResolveEnv {
	return ResolveEnv{Tokens: func() []config.StaticToken { return tokens }, StoreLocked: func() bool { return locked }, Broker: true}
}

// A bearer entry is the in-box pipe: a plain command server, node and the
// script's path in the Library mount and the entry's name. The token and the
// upstream address stay on the host: they are in the grant, never in the server.
func TestResolveBearerEntry(t *testing.T) {
	const secret = "s3cr3t-value"
	tk := kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com"})
	tk.ConfigEnv = map[string]string{"KB_HINT": secret}
	e := kbBearerEntry()
	got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", kbResolveEnv(false, tk))
	if len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
	want := bundle.LibServer{Name: "docs-kb", Entry: "docs-kb", Probe: "", Token: "kb-tok",
		Server: map[string]any{"type": "stdio", "command": "node", "args": []string{"/opt/agent-library/culibox-mcp.js", "docs-kb"}}}
	if !reflect.DeepEqual(got.MCP[0], want) {
		t.Fatalf("server = %+v\nwant     %+v", got.MCP[0], want)
	}
	if PipeCommand != "node" || !reflect.DeepEqual(PipeArgs("x"), []string{bundle.BoxLibraryDir + "/" + PipeScriptName, "x"}) {
		t.Fatalf("pipe = %s %v", PipeCommand, PipeArgs("x"))
	}
	wantGrant := []config.LibraryGrant{{Name: "docs-kb", URL: "https://kb.example.com/mcp", Host: "kb.example.com",
		Token: "kb-tok", Added: e.Added.At}}
	if !reflect.DeepEqual(got.Grants, wantGrant) {
		t.Fatalf("grants = %+v", got.Grants)
	}
	j, err := json.Marshal(got.MCP[0].Server)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{secret, "kb-tok", "kb.example.com", "https://", "v-kb-tok", "KB_"} {
		if strings.Contains(string(j), leak) {
			t.Fatalf("the server names %q: %s", leak, j)
		}
	}
	// An entry with no recorded add time still composes; its grant has none.
	e.Added = nil
	got = Resolve([]Entry{e}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", kbResolveEnv(false, tk))
	if len(got.Grants) != 1 || !got.Grants[0].Added.IsZero() || len(got.MCP) != 1 {
		t.Fatalf("no add time: %+v", got)
	}
	if got.Empty() {
		t.Fatal("a set with a server is empty")
	}
}

// A bearer entry the session cannot use is left out with its reason: no
// broker to forward through, no token entry of its name that may be sent to
// its host on 443 as a public host, or a locked store holding that token's
// value. A token whose value is not in the store loads while the store is
// locked. Nothing is granted for an entry left out.
func TestResolveBearerLeftOut(t *testing.T) {
	need := bundle.Drop{Kind: "mcp", Name: "docs-kb", Entry: "docs-kb", Code: bundle.CodeCredential, Host: "kb.example.com",
		Reason: "needs a token for kb.example.com"}
	locked := bundle.Drop{Kind: "mcp", Name: "docs-kb", Entry: "docs-kb", Code: bundle.CodeStoreLocked, Reason: "credential store locked"}
	notInBox := bundle.Drop{Kind: "mcp", Name: "docs-kb", Entry: "docs-kb", Code: bundle.CodeImage, Reason: bundle.ReasonNotInBox}
	good := config.TokenEgress{Host: "kb.example.com"}
	envRef := kbBearerTok("kb-tok", good)
	envRef.Value = config.KeyRef{Type: "env", Var: "KB_TOKEN"}
	for _, c := range []struct {
		name string
		env  ResolveEnv
		want *bundle.Drop // nil: it loads
	}{
		{"no token entry of the name", kbResolveEnv(false, kbBearerTok("other-tok", good)), &need},
		{"no tokens at all", ResolveEnv{Broker: true}, &need},
		{"the token does not list the host", kbResolveEnv(false, kbBearerTok("kb-tok", config.TokenEgress{Host: "api.example.com"})), &need},
		{"the token lists the host on 8443", kbResolveEnv(false, kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com", Port: 8443})), &need},
		{"the token lists the host as private", kbResolveEnv(false, kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com", Private: true})), &need},
		{"the token's port 443 written out", kbResolveEnv(false, kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com", Port: 443})), nil},
		{"store locked, a store value", kbResolveEnv(true, kbBearerTok("kb-tok", good)), &locked},
		{"store locked, an env value loads", kbResolveEnv(true, envRef), nil},
		{"store state unknown", ResolveEnv{Tokens: func() []config.StaticToken { return []config.StaticToken{kbBearerTok("kb-tok", good)} }, Broker: true}, nil},
		{"no broker", ResolveEnv{Tokens: kbResolveEnv(false, kbBearerTok("kb-tok", good)).Tokens, StoreLocked: func() bool { return false }}, &notInBox},
		{"no broker and no token", ResolveEnv{}, &notInBox},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", c.env)
			if c.want == nil {
				if len(got.MCP) != 1 || len(got.Drops) != 0 || len(got.Grants) != 1 {
					t.Fatalf("got %+v", got)
				}
				return
			}
			if len(got.MCP) != 0 || len(got.Grants) != 0 || !reflect.DeepEqual(got.Drops, []bundle.Drop{*c.want}) {
				t.Fatalf("got %+v\nwant drop %+v", got, *c.want)
			}
		})
	}
	// A malformed bearer entry (it fails Validate: no single host) is never
	// composed, neither as the pipe nor as a plain url server.
	bad := kbBearerEntry()
	bad.Needs.Hosts = nil
	got := Resolve([]Entry{bad}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", kbResolveEnv(false, kbBearerTok("kb-tok", good)))
	if len(got.MCP) != 0 || len(got.Grants) != 0 || !reflect.DeepEqual(got.Drops, []bundle.Drop{notInBox}) {
		t.Fatalf("malformed: got %+v", got)
	}
	// An address the broker could never forward to (a port that is not 443,
	// or a host that is not the entry's one host) is left out the same way,
	// never given a pipe that cannot work; 443 written out loads.
	for _, c := range []struct {
		url  string
		want *bundle.Drop
	}{
		{"https://kb.example.com:8443/mcp", &notInBox},
		{"https://api.example.com/mcp", &notInBox},
		{"https://kb.example.com.evil.test/mcp", &notInBox},
		{"https://kb.example.com:443/mcp", nil},
		{"https://KB.example.com/mcp", nil},
	} {
		e := kbBearerEntry()
		e.Source.URL = c.url
		got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", kbResolveEnv(false, kbBearerTok("kb-tok", good)))
		if c.want == nil {
			if len(got.MCP) != 1 || len(got.Drops) != 0 || len(got.Grants) != 1 {
				t.Fatalf("%s: got %+v", c.url, got)
			}
			continue
		}
		if len(got.MCP) != 0 || len(got.Grants) != 0 || !reflect.DeepEqual(got.Drops, []bundle.Drop{*c.want}) {
			t.Fatalf("%s: got %+v", c.url, got)
		}
	}
}

// A bearer entry's token is the entry's own until the project chooses one. A
// chosen token is used instead (it need not be bound to the project: a bearer
// token never enters the box), and a choice that cannot be used never falls back
// to the entry's own token.
func TestResolveBearerPickToken(t *testing.T) {
	good := config.TokenEgress{Host: "kb.example.com"}
	env := kbResolveEnv(false, kbBearerTok("kb-tok", good), kbBearerTok("pick-tok", good))
	bound := []config.StaticToken{kbBearerTok("other-bound", good)}
	got := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{mcpPick("docs-kb", "pick-tok")}, bound, noVersions, "agentbox-env", env)
	if len(got.MCP) != 1 || len(got.Grants) != 1 || got.Grants[0].Token != "pick-tok" || !got.Grants[0].Chosen || got.MCP[0].Name != "docs-kb" {
		t.Fatalf("got %+v", got)
	}
	// The pick names a token that does not exist: left out once, asking to choose
	// again; the entry's own token is not used.
	got = Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{mcpPick("docs-kb", "gone")}, nil, noVersions, "agentbox-env", env)
	if len(got.MCP) != 0 || len(got.Grants) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeTokenChoice {
		t.Fatalf("gone: got %+v", got)
	}
	// Only the entry's own token may be sent to the host: the pick's may not.
	env = kbResolveEnv(false, kbBearerTok("kb-tok", good), kbBearerTok("pick-tok", config.TokenEgress{Host: "api.example.com"}))
	got = Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{mcpPick("docs-kb", "pick-tok")}, nil, noVersions, "agentbox-env", env)
	if len(got.MCP) != 0 || len(got.Grants) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeTokenChoice {
		t.Fatalf("pick token used: got %+v", got)
	}
}

// A remote server with no token is unchanged by the bearer rules: a url server,
// with or without a broker, and no grant.
func TestResolveRemoteServerNeedsNoBroker(t *testing.T) {
	e := Entry{Name: "docs-kb", Kind: KindMCP, Origin: OriginAdded, Source: Source{Type: "url", URL: "https://kb.example.com/mcp"}}
	for _, env := range []ResolveEnv{{}, kbResolveEnv(true)} {
		got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", env)
		if len(got.MCP) != 1 || len(got.Grants) != 0 || got.MCP[0].Server["type"] != "http" {
			t.Fatalf("got %+v", got)
		}
	}
}

// --- #448: one stdio server per chosen token ---

func multiPick(name string, tokens ...string) config.LibraryPick {
	return config.LibraryPick{Kind: "mcp", Name: name, Tokens: tokens}
}

func sentryTok(name string) config.StaticToken { return tok(name, "sentry", "SENTRY_ACCESS_TOKEN") }

func serverNames(got SessionSet) []string {
	out := []string{}
	for _, s := range got.MCP {
		out = append(out, s.Name)
	}
	return out
}

func TestResolveMultiToken(t *testing.T) {
	entries := Shipped()
	long := strings.Repeat("a", 60) // "sentry-" + 60 is over 63
	for _, c := range []struct {
		name    string
		saved   []string
		bound   []config.StaticToken
		servers []string
		tokens  []string
		drops   []bundle.Drop
	}{
		{name: "no saved, none bound", drops: []bundle.Drop{
			{Kind: "mcp", Name: "sentry", Code: bundle.CodeCredential, Entry: "sentry", Provider: "Sentry", Reason: "needs a Sentry token"}}},
		{name: "no saved, one bound", bound: []config.StaticToken{sentryTok("a")}, servers: []string{"sentry"}, tokens: []string{"a"}},
		{name: "no saved, two bound", bound: []config.StaticToken{sentryTok("a"), sentryTok("b")}, drops: []bundle.Drop{
			{Kind: "mcp", Name: "sentry", Code: bundle.CodeTokenChoice, Entry: "sentry", Provider: "Sentry", Reason: "choose which Sentry tokens it uses"}}},
		{name: "two saved, both bound, in saved order", saved: []string{"sentry-staging", "sentry-prod"},
			bound:   []config.StaticToken{sentryTok("sentry-prod"), sentryTok("sentry-staging")},
			servers: []string{"sentry-staging", "sentry-prod"}, tokens: []string{"sentry-staging", "sentry-prod"}},
		{name: "two saved without the entry prefix", saved: []string{"prod", "eu"},
			bound:   []config.StaticToken{sentryTok("prod"), sentryTok("eu")},
			servers: []string{"sentry-prod", "sentry-eu"}, tokens: []string{"prod", "eu"}},
		{name: "one saved keeps the entry name", saved: []string{"sentry-prod"},
			bound:   []config.StaticToken{sentryTok("sentry-prod"), sentryTok("sentry-staging")},
			servers: []string{"sentry"}, tokens: []string{"sentry-prod"}},
		{name: "one of two saved is stale: the rest starts, named by the saved count", saved: []string{"sentry-prod", "gone"},
			bound:   []config.StaticToken{sentryTok("sentry-prod")},
			servers: []string{"sentry-prod"}, tokens: []string{"sentry-prod"},
			drops: []bundle.Drop{{Kind: "mcp", Name: "sentry-gone", Code: bundle.CodeTokenStale, Entry: "sentry", Token: "gone",
				Reason: "the chosen Sentry token gone is no longer in this project"}}},
		{name: "all stale, none bound", saved: []string{"gone1", "gone2"}, drops: []bundle.Drop{
			{Kind: "mcp", Name: "sentry", Code: bundle.CodeCredential, Entry: "sentry", Provider: "Sentry", Reason: "needs a Sentry token"}}},
		{name: "all stale, one bound", saved: []string{"gone1", "gone2"}, bound: []config.StaticToken{sentryTok("a")}, drops: []bundle.Drop{
			{Kind: "mcp", Name: "sentry", Code: bundle.CodeTokenChoice, Entry: "sentry", Provider: "Sentry", Reason: "choose which Sentry tokens it uses"}}},
		{name: "a token of another provider is stale", saved: []string{"a", "g"},
			bound:   []config.StaticToken{sentryTok("a"), tok("g", "grafana", "GRAFANA_URL")},
			servers: []string{"sentry-a"}, tokens: []string{"a"},
			drops: []bundle.Drop{{Kind: "mcp", Name: "sentry-g", Code: bundle.CodeTokenStale, Entry: "sentry", Token: "g",
				Reason: "the chosen Sentry token g is no longer in this project"}}},
		{name: "a derived name over 63 characters is left out, never truncated", saved: []string{long, "b"},
			bound:   []config.StaticToken{sentryTok(long), sentryTok("b")},
			servers: []string{"sentry-b"}, tokens: []string{"b"},
			drops: []bundle.Drop{{Kind: "mcp", Name: "sentry-" + long, Code: bundle.CodeNameTooLong, Entry: "sentry", Token: long,
				Reason: "sentry-" + long + ": name too long, rename the token"}}},
		{name: "a token lacking the variables leaves out only its server", saved: []string{"a", "bare", "c"},
			bound:   []config.StaticToken{sentryTok("a"), tok("bare", "sentry", "SOMETHING_ELSE"), sentryTok("c")},
			servers: []string{"sentry-a", "sentry-c"}, tokens: []string{"a", "c"},
			drops: []bundle.Drop{{Kind: "mcp", Name: "sentry-bare", Code: bundle.CodeCredential, Entry: "sentry", Provider: "Sentry",
				Reason: "needs a Sentry token"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var picks []config.LibraryPick
			if c.saved != nil {
				picks = []config.LibraryPick{multiPick("sentry", c.saved...)}
			} else {
				picks = []config.LibraryPick{multiPick("sentry")}
			}
			got := Resolve(entries, picks, c.bound, noVersions, "agentbox-env", ResolveEnv{})
			if gs := serverNames(got); !reflect.DeepEqual(gs, append([]string{}, c.servers...)) {
				t.Fatalf("servers = %v, want %v", gs, c.servers)
			}
			for i, s := range got.MCP {
				if s.Token != c.tokens[i] || s.Entry != "sentry" {
					t.Fatalf("server %d = %+v, want token %q", i, s, c.tokens[i])
				}
			}
			if !reflect.DeepEqual(got.Drops, c.drops) {
				t.Fatalf("drops = %+v\nwant    %+v", got.Drops, c.drops)
			}
		})
	}
}

func TestResolveArgvOneToken(t *testing.T) {
	saved := []string{"sentry-prod", "sentry-staging", "sentry-eu"}
	var bound []config.StaticToken
	for _, n := range saved {
		bound = append(bound, sentryTok(n))
	}
	got := Resolve(Shipped(), []config.LibraryPick{multiPick("sentry", saved...)}, bound, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 3 {
		t.Fatalf("servers = %v", serverNames(got))
	}
	for _, s := range got.MCP {
		a := argv(s)
		if len(a) == 0 || a[0] != s.Token {
			t.Fatalf("%s: args[0] = %v, token %q", s.Name, a, s.Token)
		}
		for _, other := range saved {
			if other == s.Token {
				continue
			}
			for _, arg := range a {
				if strings.Contains(arg, other) {
					t.Fatalf("%s: args hold another token %q: %v", s.Name, other, a)
				}
			}
		}
	}
}

func TestResolveVarsPerServer(t *testing.T) {
	got := Resolve(Shipped(), []config.LibraryPick{multiPick("sentry", "a", "b")},
		[]config.StaticToken{sentryTok("a"), sentryTok("b")}, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 2 {
		t.Fatalf("servers = %v", serverNames(got))
	}
	a, b := argv(got.MCP[0]), argv(got.MCP[1])
	if len(a) < 5 || len(a) != len(b) || a[0] != "a" || b[0] != "b" || a[2] != "/bin/sh" || a[3] != "-c" {
		t.Fatalf("args = %v / %v", a, b)
	}
	if a[4] == "" || !reflect.DeepEqual(a[1:], b[1:]) {
		t.Fatalf("the launch script and the rest must be the same mapping:\n%v\n%v", a, b)
	}
}

func TestResolveNameClash(t *testing.T) {
	entries := append(Shipped(), Entry{Name: "sentry-prod", Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "image", Command: "other-mcp"},
		Needs:  Needs{Provider: "other", ProviderLabel: "Other"}})
	bound := []config.StaticToken{sentryTok("prod"), sentryTok("staging"), tok("o", "other")}
	picks := []config.LibraryPick{multiPick("sentry-prod"), multiPick("sentry", "prod", "staging")}
	for i := 0; i < 20; i++ {
		got := Resolve(entries, picks, bound, noVersions, "agentbox-env", ResolveEnv{})
		if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"sentry-prod", "sentry-staging"}) {
			t.Fatalf("run %d: servers = %v", i, gs)
		}
		if got.MCP[0].Entry != "sentry-prod" || got.MCP[0].Token != "o" {
			t.Fatalf("run %d: the first pick must win the name: %+v", i, got.MCP[0])
		}
		want := []bundle.Drop{{Kind: "mcp", Name: "sentry-prod", Code: bundle.CodeNameClash, Entry: "sentry",
			Reason: "another library server has this name"}}
		if !reflect.DeepEqual(got.Drops, want) {
			t.Fatalf("run %d: drops = %+v", i, got.Drops)
		}
	}
}

// A server left out as stale or too long still holds its name: while Sentry's
// prod token is unbound, a later entry named sentry-prod must not take the name,
// or it would lose it back when the token is bound again (a tool name would
// change meaning between sessions).
func TestResolveLeftOutServerKeepsItsName(t *testing.T) {
	added := Entry{Name: "sentry-prod", Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "image", Command: "other-mcp"},
		Needs:  Needs{Provider: "other", ProviderLabel: "Other"}}
	entries := append(Shipped(), added)
	bound := []config.StaticToken{sentryTok("staging"), tok("o", "other")} // prod is unbound
	picks := []config.LibraryPick{multiPick("sentry", "prod", "staging"), multiPick("sentry-prod")}
	for i := 0; i < 20; i++ {
		got := Resolve(entries, picks, bound, noVersions, "agentbox-env", ResolveEnv{})
		if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"sentry-staging"}) {
			t.Fatalf("run %d: servers = %v", i, gs)
		}
		want := []bundle.Drop{
			{Kind: "mcp", Name: "sentry-prod", Code: bundle.CodeTokenStale, Entry: "sentry", Token: "prod", Reason: "the chosen Sentry token prod is no longer in this project"},
			{Kind: "mcp", Name: "sentry-prod", Code: bundle.CodeNameClash, Entry: "sentry-prod", Reason: ReasonNameClash},
		}
		if !reflect.DeepEqual(got.Drops, want) {
			t.Fatalf("run %d: drops = %+v", i, got.Drops)
		}
	}
	// A server whose name is too long is held the same way.
	long := strings.Repeat("a", 60)
	clashing := Entry{Name: "sentry-" + long, Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "image", Command: "other-mcp"},
		Needs:  Needs{Provider: "other", ProviderLabel: "Other"}}
	got := Resolve(append(Shipped(), clashing), []config.LibraryPick{multiPick("sentry", long, "staging"), multiPick(clashing.Name)},
		[]config.StaticToken{sentryTok(long), sentryTok("staging"), tok("o", "other")}, noVersions, "agentbox-env", ResolveEnv{})
	var codes []string
	for _, d := range got.Drops {
		codes = append(codes, d.Code)
	}
	if want := []string{bundle.CodeNameTooLong, bundle.CodeNameClash}; !reflect.DeepEqual(codes, want) {
		t.Fatalf("too long: drops = %+v", got.Drops)
	}
}

func TestResolveLibServerProd(t *testing.T) {
	prod := sentryTok("p")
	prod.Prod = true
	got := Resolve(Shipped(), []config.LibraryPick{multiPick("sentry", "p", "q")},
		[]config.StaticToken{prod, sentryTok("q")}, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 2 || !got.MCP[0].Prod || got.MCP[1].Prod {
		t.Fatalf("servers = %+v", got.MCP)
	}
	one := Resolve(Shipped(), []config.LibraryPick{mcpPick("sentry", "")}, []config.StaticToken{prod}, noVersions, "agentbox-env", ResolveEnv{})
	if len(one.MCP) != 1 || !one.MCP[0].Prod || one.MCP[0].Token != "p" {
		t.Fatalf("default server = %+v", one.MCP)
	}
}

// A project saved before several tokens: one token, the entry's name, as it
// started before.
func TestResolveOldChoiceStartsTheSameServer(t *testing.T) {
	got := Resolve(Shipped(), []config.LibraryPick{multiPick("sentry", "sentry-prod")},
		[]config.StaticToken{sentryTok("sentry-prod"), sentryTok("sentry-staging")}, noVersions, "agentbox-env", ResolveEnv{})
	if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"sentry"}) || argv(got.MCP[0])[0] != "sentry-prod" || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// Resolve never reorders or edits a pick's tokens: launcher and web copies
// share the slice.
func TestResolveLeavesPickTokensAlone(t *testing.T) {
	p := multiPick("sentry", "z", "gone", "a")
	Resolve(Shipped(), []config.LibraryPick{p}, []config.StaticToken{sentryTok("a"), sentryTok("z")}, noVersions, "agentbox-env", ResolveEnv{})
	if !reflect.DeepEqual(p.Tokens, []string{"z", "gone", "a"}) {
		t.Fatalf("tokens = %v", p.Tokens)
	}
}

func TestServerName(t *testing.T) {
	long := strings.Repeat("b", 57)
	for _, c := range []struct {
		entry string
		saved []string
		token string
		want  string
		ok    bool
	}{
		{"sentry", nil, "a", "sentry", true},
		{"sentry", []string{"a"}, "a", "sentry", true},
		{"sentry", []string{"sentry-prod", "x"}, "sentry-prod", "sentry-prod", true},
		{"sentry", []string{"prod", "x"}, "prod", "sentry-prod", true},
		{"sentry", []string{"sentryprod", "x"}, "sentryprod", "sentry-sentryprod", true},
		{"sentry", []string{long, "x"}, long, "sentry-" + long, false},
	} {
		if got, ok := ServerName(c.entry, c.saved, c.token); got != c.want || ok != c.ok {
			t.Errorf("ServerName(%q, %v, %q) = %q, %v; want %q, %v", c.entry, c.saved, c.token, got, ok, c.want, c.ok)
		}
	}
}

// A bearer entry that loses a name to an earlier server takes its grant with
// it: a grant left behind would let the box reach it under the winner's name.
func TestResolveNameClashDropsTheLosersGrant(t *testing.T) {
	kb := kbBearerEntry()
	kb.Name = "sentry-prod"
	entries := append(Shipped(), kb)
	tk := kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com"})
	picks := []config.LibraryPick{multiPick("sentry", "prod", "staging"), multiPick("sentry-prod")}
	bound := []config.StaticToken{sentryTok("prod"), sentryTok("staging")}
	got := Resolve(entries, picks, bound, noVersions, "agentbox-env", kbResolveEnv(false, tk))
	if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"sentry-prod", "sentry-staging"}) || got.MCP[0].Entry != "sentry" {
		t.Fatalf("servers = %+v", got.MCP)
	}
	if len(got.Grants) != 0 {
		t.Fatalf("the loser's grant survived: %+v", got.Grants)
	}
	want := []bundle.Drop{{Kind: "mcp", Name: "sentry-prod", Code: bundle.CodeNameClash, Entry: "sentry-prod", Reason: ReasonNameClash}}
	if !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("drops = %+v", got.Drops)
	}
}

// --- #448: one pipe and grant per chosen token (bearer entries) ---

// kbBothTokens is two token entries that may each be sent to the entry's host.
func kbBothTokens(a, b string) ResolveEnv {
	good := config.TokenEgress{Host: "kb.example.com"}
	return kbResolveEnv(false, kbBearerTok(a, good), kbBearerTok(b, good))
}

func pipeServer(name, token string, prod bool) bundle.LibServer {
	return bundle.LibServer{Name: name, Entry: "docs-kb", Token: token, Prod: prod,
		Server: map[string]any{"type": "stdio", "command": "node", "args": PipeArgs(name)}}
}

func TestResolveBearerChosen(t *testing.T) {
	e := kbBearerEntry()
	env := kbBothTokens("t1", "t2")
	got := Resolve([]Entry{e}, []config.LibraryPick{multiPick("docs-kb", "t1", "t2")}, nil, noVersions, "agentbox-env", env)
	if len(got.Drops) != 0 {
		t.Fatalf("drops = %+v", got.Drops)
	}
	if want := []bundle.LibServer{pipeServer("docs-kb-t1", "t1", false), pipeServer("docs-kb-t2", "t2", false)}; !reflect.DeepEqual(got.MCP, want) {
		t.Fatalf("servers = %+v\nwant     %+v", got.MCP, want)
	}
	grant := func(name, token string) config.LibraryGrant {
		return config.LibraryGrant{Name: name, Entry: "docs-kb", URL: "https://kb.example.com/mcp", Host: "kb.example.com",
			Token: token, Chosen: true, Added: e.Added.At}
	}
	if want := []config.LibraryGrant{grant("docs-kb-t1", "t1"), grant("docs-kb-t2", "t2")}; !reflect.DeepEqual(got.Grants, want) {
		t.Fatalf("grants = %+v\nwant     %+v", got.Grants, want)
	}
	// One saved token keeps the entry's name; the grant is still the choice's.
	one := Resolve([]Entry{e}, []config.LibraryPick{multiPick("docs-kb", "t2")}, nil, noVersions, "agentbox-env", env)
	if len(one.MCP) != 1 || one.MCP[0].Name != "docs-kb" || one.MCP[0].Token != "t2" || len(one.Grants) != 1 ||
		one.Grants[0].Token != "t2" || !one.Grants[0].Chosen || one.Grants[0].Name != "docs-kb" {
		t.Fatalf("one chosen: %+v", one)
	}
	// A token the entry did not name but the choice did is sent to its host.
	// The name is the token's when it already starts with "<entry>-".
	named := Resolve([]Entry{e}, []config.LibraryPick{multiPick("docs-kb", "docs-kb-prod", "t2")}, nil, noVersions, "agentbox-env",
		kbBothTokens("docs-kb-prod", "t2"))
	if gs := serverNames(named); !reflect.DeepEqual(gs, []string{"docs-kb-prod", "docs-kb-t2"}) {
		t.Fatalf("names = %v", gs)
	}
}

func TestResolveBearerProd(t *testing.T) {
	good := config.TokenEgress{Host: "kb.example.com"}
	p := kbBearerTok("p", good)
	p.Prod = true
	got := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{multiPick("docs-kb", "p", "q")}, nil, noVersions, "agentbox-env",
		kbResolveEnv(false, p, kbBearerTok("q", good)))
	if len(got.MCP) != 2 || !got.MCP[0].Prod || got.MCP[1].Prod {
		t.Fatalf("servers = %+v", got.MCP)
	}
	// The default token is named and flagged too.
	d := kbBearerTok("kb-tok", good)
	d.Prod = true
	one := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env", kbResolveEnv(false, d))
	if len(one.MCP) != 1 || one.MCP[0].Token != "kb-tok" || !one.MCP[0].Prod {
		t.Fatalf("default server = %+v", one.MCP)
	}
}

func TestResolveBearerDefault(t *testing.T) {
	e := kbBearerEntry()
	got := Resolve([]Entry{e}, []config.LibraryPick{mcpPick("docs-kb", "")}, nil, noVersions, "agentbox-env",
		kbResolveEnv(false, kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com"})))
	want := []config.LibraryGrant{{Name: "docs-kb", URL: "https://kb.example.com/mcp", Host: "kb.example.com", Token: "kb-tok", Added: e.Added.At}}
	if !reflect.DeepEqual(got.Grants, want) || got.Grants[0].Chosen || len(got.MCP) != 1 || got.MCP[0].Name != "docs-kb" {
		t.Fatalf("got %+v", got)
	}
}

// A hand-edited config with "tokens": [] is no choice, as no "tokens" is: the
// entry's own token, never another one.
func TestResolveBearerEmptyTokensIsDefault(t *testing.T) {
	good := config.TokenEgress{Host: "kb.example.com"}
	env := kbResolveEnv(false, kbBearerTok("kb-tok", good), kbBearerTok("other", good))
	got := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{{Kind: "mcp", Name: "docs-kb", Tokens: []string{}}}, nil, noVersions, "agentbox-env", env)
	if len(got.Grants) != 1 || got.Grants[0].Token != "kb-tok" || got.Grants[0].Chosen || len(got.MCP) != 1 || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// One chosen token that no longer may go to the entry's host is left out by its
// own server's name; the other still starts, under the name the saved count gave.
func TestResolveBearerChosenStale(t *testing.T) {
	good := config.TokenEgress{Host: "kb.example.com"}
	other := config.TokenEgress{Host: "api.example.com"}
	e := []Entry{kbBearerEntry()}
	run := func(env ResolveEnv, tokens ...string) SessionSet {
		return Resolve(e, []config.LibraryPick{multiPick("docs-kb", tokens...)}, nil, noVersions, "agentbox-env", env)
	}
	// Some stale, one valid: the valid one starts, named by the saved count; the
	// stale one is left out by its own server's name, coded so the page offers
	// "Choose tokens", with the token's name.
	staleT2 := []bundle.Drop{{Kind: "mcp", Name: "docs-kb-t2", Code: bundle.CodeTokenStale, Entry: "docs-kb", Token: "t2",
		Host: "kb.example.com", Reason: "needs a token for kb.example.com"}}
	got := run(kbResolveEnv(false, kbBearerTok("t1", good), kbBearerTok("t2", other)), "t1", "t2")
	if want := []bundle.LibServer{pipeServer("docs-kb-t1", "t1", false)}; !reflect.DeepEqual(got.MCP, want) {
		t.Fatalf("servers = %+v", got.MCP)
	}
	if len(got.Grants) != 1 || got.Grants[0].Name != "docs-kb-t1" {
		t.Fatalf("grants = %+v", got.Grants)
	}
	if !reflect.DeepEqual(got.Drops, staleT2) {
		t.Fatalf("drops = %+v", got.Drops)
	}
	// A token that is gone altogether is the same.
	got = run(kbResolveEnv(false, kbBearerTok("t1", good)), "t1", "t2")
	if len(got.MCP) != 1 || len(got.Grants) != 1 || !reflect.DeepEqual(got.Drops, staleT2) {
		t.Fatalf("gone: %+v", got)
	}
	// Every saved token stale and a token that may be sent to the host exists:
	// one drop by the entry's name, asking to choose again. The entry's own token
	// is not used.
	choose := []bundle.Drop{{Kind: "mcp", Name: "docs-kb", Code: bundle.CodeTokenChoice, Entry: "docs-kb",
		Host: "kb.example.com", Reason: "choose which tokens for kb.example.com it uses"}}
	for _, c := range []struct {
		name   string
		env    ResolveEnv
		tokens []string
	}{
		{"two stale, the entry's own token is a candidate", kbResolveEnv(false, kbBearerTok("kb-tok", good)), []string{"t1", "t2"}},
		{"one stale, another candidate", kbResolveEnv(false, kbBearerTok("t1", good), kbBearerTok("t2", other)), []string{"t2"}},
	} {
		got = run(c.env, c.tokens...)
		if len(got.MCP) != 0 || len(got.Grants) != 0 || !reflect.DeepEqual(got.Drops, choose) {
			t.Fatalf("%s: %+v", c.name, got)
		}
	}
	// Every saved token stale and no token may be sent to the host: one drop by
	// the entry's name that sends the user to Credentials.
	need := []bundle.Drop{{Kind: "mcp", Name: "docs-kb", Code: bundle.CodeCredential, Entry: "docs-kb", Host: "kb.example.com",
		Reason: "needs a token for kb.example.com"}}
	for _, c := range []struct {
		name   string
		env    ResolveEnv
		tokens []string
	}{
		{"two saved, none may go to the host", kbResolveEnv(false, kbBearerTok("t1", other), kbBearerTok("t2", other)), []string{"t1", "t2"}},
		{"one saved, gone, no tokens", ResolveEnv{Broker: true}, []string{"t1"}},
	} {
		got = run(c.env, c.tokens...)
		if len(got.MCP) != 0 || len(got.Grants) != 0 || !reflect.DeepEqual(got.Drops, need) {
			t.Fatalf("%s: %+v", c.name, got)
		}
	}
}

// A locked store leaves out only the chosen tokens whose value is in it; a name
// over the limit is left out, never cut.
func TestResolveBearerChosenLockedAndLong(t *testing.T) {
	good := config.TokenEgress{Host: "kb.example.com"}
	inEnv := kbBearerTok("t2", good)
	inEnv.Value = config.KeyRef{Type: "env", Var: "KB_T2"}
	got := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{multiPick("docs-kb", "t1", "t2")}, nil, noVersions, "agentbox-env",
		kbResolveEnv(true, kbBearerTok("t1", good), inEnv))
	if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"docs-kb-t2"}) || len(got.Grants) != 1 {
		t.Fatalf("locked: %+v", got)
	}
	if want := []bundle.Drop{{Kind: "mcp", Name: "docs-kb-t1", Code: bundle.CodeStoreLocked, Entry: "docs-kb", Reason: ReasonStoreLocked}}; !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("locked drops = %+v", got.Drops)
	}
	long := strings.Repeat("b", 60)
	got = Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{multiPick("docs-kb", "t1", long)}, nil, noVersions, "agentbox-env", kbBothTokens("t1", long))
	name := "docs-kb-" + long
	if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"docs-kb-t1"}) || len(got.Grants) != 1 ||
		len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeNameTooLong || got.Drops[0].Name != name || got.Drops[0].Token != long {
		t.Fatalf("long: %+v", got)
	}
}

// Two bearer servers of the pick get one name: the first token keeps it and
// the later one is left out with its grant. The winner's grant stays, so the
// server shown as loaded has its grant.
func TestResolveClashDropsGrant(t *testing.T) {
	// The entry kbBearerEntry is "docs-kb". "t" gives docs-kb-t; so does "docs-kb-t".
	env := kbBothTokens("t", "docs-kb-t")
	got := Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{multiPick("docs-kb", "t", "docs-kb-t")}, nil, noVersions, "agentbox-env", env)
	if want := []bundle.LibServer{pipeServer("docs-kb-t", "t", false)}; !reflect.DeepEqual(got.MCP, want) {
		t.Fatalf("servers = %+v", got.MCP)
	}
	if len(got.Grants) != 1 || got.Grants[0].Name != "docs-kb-t" || got.Grants[0].Token != "t" {
		t.Fatalf("grants = %+v: want exactly the first token's", got.Grants)
	}
	if want := []bundle.Drop{{Kind: "mcp", Name: "docs-kb-t", Code: bundle.CodeNameClash, Entry: "docs-kb", Reason: ReasonNameClash}}; !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("drops = %+v", got.Drops)
	}
	// Reversed: the other token is first, so it is the one that stays.
	got = Resolve([]Entry{kbBearerEntry()}, []config.LibraryPick{multiPick("docs-kb", "docs-kb-t", "t")}, nil, noVersions, "agentbox-env", env)
	if len(got.Grants) != 1 || got.Grants[0].Token != "docs-kb-t" || len(got.MCP) != 1 || got.MCP[0].Token != "docs-kb-t" {
		t.Fatalf("reversed: %+v", got)
	}
}

// The same on a stdio entry: one server, one name_clash drop.
func TestResolveClashOneEntryTwoTokensStdio(t *testing.T) {
	got := Resolve(Shipped(), []config.LibraryPick{multiPick("sentry", "prod", "sentry-prod")}, []config.StaticToken{sentryTok("prod"), sentryTok("sentry-prod")},
		noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 1 || got.MCP[0].Name != "sentry-prod" || got.MCP[0].Token != "prod" {
		t.Fatalf("servers = %+v", got.MCP)
	}
	if want := []bundle.Drop{{Kind: "mcp", Name: "sentry-prod", Code: bundle.CodeNameClash, Entry: "sentry", Reason: ReasonNameClash}}; !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("drops = %+v", got.Drops)
	}
}

// The broker refuses a session's MCP stream past broker.MCPStreamsPerSession as
// busy, and each loaded pipe holds one stream from its start: three remote
// entries with 6 tokens each (18 pipes) keep the first 16 in pick and saved
// order, and the last two are left out with no grant, so the preview and the
// start note never list a pipe the broker will refuse. A stdio server holds no
// stream and does not count.
func TestResolvePipeCapPerSession(t *testing.T) {
	if broker.MCPStreamsPerSession != 16 {
		t.Fatalf("MCPStreamsPerSession = %d, the case below is written for 16", broker.MCPStreamsPerSession)
	}
	var entries []Entry
	var picks []config.LibraryPick
	var tokens []config.StaticToken
	for _, n := range []string{"kb1", "kb2", "kb3"} {
		host := n + ".example.com"
		entries = append(entries, Entry{Name: n, Kind: KindMCP, Origin: OriginAdded,
			Source: Source{Type: "url", URL: "https://" + host + "/mcp"},
			Needs:  Needs{Hosts: []string{host}, Auth: AuthBearer, Token: n + "-t0"}})
		var saved []string
		for i := range 6 {
			name := fmt.Sprintf("%s-t%d", n, i)
			saved = append(saved, name)
			tokens = append(tokens, kbBearerTok(name, config.TokenEgress{Host: host}))
		}
		picks = append(picks, multiPick(n, saved...))
	}
	entries = append(entries, Shipped()...)
	picks = append(picks, mcpPick("sentry", ""))
	env := kbResolveEnv(false, tokens...)
	got := Resolve(entries, picks, []config.StaticToken{sentryTok("s")}, noVersions, "agentbox-env", env)
	names := serverNames(got)
	if len(names) != 17 || names[15] != "kb3-t3" || names[16] != "sentry" {
		t.Fatalf("servers = %v, want the first 16 pipes then sentry", names)
	}
	if len(got.Grants) != 16 || got.Grants[15].Name != "kb3-t3" {
		t.Fatalf("grants = %d, last %+v", len(got.Grants), got.Grants[len(got.Grants)-1])
	}
	for _, g := range got.Grants {
		if g.Name == "kb3-t4" || g.Name == "kb3-t5" {
			t.Fatalf("a left-out pipe kept its grant: %+v", g)
		}
	}
	want := []bundle.Drop{
		{Kind: "mcp", Name: "kb3-t4", Code: bundle.CodePipeCap, Entry: "kb3", Reason: "more than 16 remote servers in one session"},
		{Kind: "mcp", Name: "kb3-t5", Code: bundle.CodePipeCap, Entry: "kb3", Reason: "more than 16 remote servers in one session"},
	}
	if !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("drops = %+v\nwant    %+v", got.Drops, want)
	}
	// At the cap exactly, nothing is left out.
	at := Resolve(entries[:3], picks[:3], nil, noVersions, "agentbox-env", kbResolveEnv(false, tokens[:16]...))
	if len(at.Grants) != 16 || len(at.Drops) != 2 || at.Drops[0].Code != bundle.CodeTokenStale || at.Drops[1].Code != bundle.CodeTokenStale {
		t.Fatalf("16 sendable tokens: grants %d, drops %+v", len(at.Grants), at.Drops)
	}
}

// atlTok is an Atlassian token of the given kind, as BuildRecipe makes it: a
// classic one reads both products' variables, a scoped one only its own.
func atlTok(name, kind string) config.StaticToken {
	t := config.StaticToken{Name: name, Provider: "atlassian", Kind: kind}
	switch kind {
	case "jira-scoped":
		t.Env = []string{"JIRA_API_TOKEN"}
		t.ConfigEnv = map[string]string{"JIRA_URL": "https://api.atlassian.com/ex/jira/x", "JIRA_USERNAME": "a@b.c", "ATLASSIAN_SITE_URL": "https://a.atlassian.net"}
	case "confluence-scoped":
		t.Env = []string{"CONFLUENCE_API_TOKEN"}
		t.ConfigEnv = map[string]string{"CONFLUENCE_URL": "https://api.atlassian.com/ex/confluence/x/wiki", "CONFLUENCE_USERNAME": "a@b.c", "ATLASSIAN_SITE_URL": "https://a.atlassian.net"}
	default:
		t.Env = []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"}
		t.ConfigEnv = map[string]string{"JIRA_URL": "https://a.atlassian.net", "ATLASSIAN_SITE_URL": "https://a.atlassian.net"}
	}
	return t
}

const confluenceReason = "mcp-atlassian cannot read Confluence with a scoped token; use the CLI: agentbox-env <token> -- curl …"

func TestComposeConfluenceScopedLeftOut(t *testing.T) {
	toks := []config.StaticToken{atlTok("atl-c", "confluence-scoped")}
	for _, pick := range []config.LibraryPick{mcpPick("atlassian", ""), mcpPick("atlassian", "atl-c")} {
		got := Resolve(Shipped(), []config.LibraryPick{pick}, toks, noVersions, "agentbox-env", ResolveEnv{})
		if len(got.MCP) != 0 {
			t.Fatalf("mcp = %+v", got.MCP)
		}
		want := []bundle.Drop{{Kind: "mcp", Name: "atlassian", Entry: "atlassian", Code: bundle.CodeTokenKind, Provider: "Atlassian", Reason: confluenceReason}}
		if !reflect.DeepEqual(got.Drops, want) {
			t.Fatalf("pick %+v: drops = %+v", pick, got.Drops)
		}
		if !strings.Contains(got.Drops[0].Reason, "agentbox-env") {
			t.Fatalf("the reason does not name the CLI route: %q", got.Drops[0].Reason)
		}
	}
}

func TestComposeJiraScopedStarts(t *testing.T) {
	toks := []config.StaticToken{atlTok("atl-j", "jira-scoped")}
	got := Resolve(Shipped(), []config.LibraryPick{mcpPick("atlassian", "")}, toks, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
	if want := []string{"atl-j", "--", "mcp-atlassian"}; !reflect.DeepEqual(argv(got.MCP[0]), want) {
		t.Fatalf("argv = %v", argv(got.MCP[0]))
	}
	// What the server reads is the token's own variables: JIRA_* and the site, no CONFLUENCE_*.
	for _, v := range toks[0].Env {
		if strings.HasPrefix(v, "CONFLUENCE_") {
			t.Fatalf("env %v", toks[0].Env)
		}
	}
	for k := range toks[0].ConfigEnv {
		if strings.HasPrefix(k, "CONFLUENCE_") {
			t.Fatalf("config %v", toks[0].ConfigEnv)
		}
	}
}

func TestComposeScopedPairStartsJira(t *testing.T) {
	toks := []config.StaticToken{atlTok("atl-c", "confluence-scoped"), atlTok("atl-j", "jira-scoped")}
	got := Resolve(Shipped(), []config.LibraryPick{mcpPick("atlassian", "")}, toks, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
	if got.MCP[0].Token != "atl-j" || got.MCP[0].Name != "atlassian" {
		t.Fatalf("server = %+v", got.MCP[0])
	}
	// Ticking the Confluence one beside the Jira one: it is left out by its own server's name, the Jira one starts.
	both := config.LibraryPick{Kind: "mcp", Name: "atlassian", Tokens: []string{"atl-c", "atl-j"}}
	got = Resolve(Shipped(), []config.LibraryPick{both}, toks, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.MCP) != 1 || got.MCP[0].Token != "atl-j" {
		t.Fatalf("mcp = %+v", got.MCP)
	}
	if len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeTokenKind || got.Drops[0].Token != "atl-c" || got.Drops[0].Reason != confluenceReason {
		t.Fatalf("drops = %+v", got.Drops)
	}
}

// A server left out for its token's kind still holds its name, like a stale or
// too long one: a later entry must not take it, or it would lose it back once
// the token is replaced.
func TestComposeKindDropKeepsItsName(t *testing.T) {
	toks := []config.StaticToken{atlTok("atl-c", "confluence-scoped"), atlTok("atl-j", "jira-scoped"), tok("o", "other")}
	held, _ := ServerName("atlassian", []string{"atl-c", "atl-j"}, "atl-c")
	added := Entry{Name: held, Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "image", Command: "other-mcp"},
		Needs:  Needs{Provider: "other", ProviderLabel: "Other"}}
	picks := []config.LibraryPick{multiPick("atlassian", "atl-c", "atl-j"), multiPick(held)}
	got := Resolve(append(Shipped(), added), picks, toks, noVersions, "agentbox-env", ResolveEnv{})
	if gs := serverNames(got); !reflect.DeepEqual(gs, []string{"atlassian-atl-j"}) {
		t.Fatalf("servers = %v", gs)
	}
	var codes []string
	for _, d := range got.Drops {
		codes = append(codes, d.Code)
	}
	if want := []string{bundle.CodeTokenKind, bundle.CodeNameClash}; !reflect.DeepEqual(codes, want) {
		t.Fatalf("drops = %+v", got.Drops)
	}
}

func TestComposeClassicUnchanged(t *testing.T) {
	toks := []config.StaticToken{atlTok("atl", ""), atlTok("atl-c", "confluence-scoped")}
	got := Resolve(Shipped(), []config.LibraryPick{mcpPick("atlassian", "")}, toks, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 0 || len(got.MCP) != 1 || got.MCP[0].Token != "atl" {
		t.Fatalf("got %+v", got)
	}
	// An unknown kind of a token is never left out (only an exact match is), and "" never matches.
	odd := atlTok("atl-x", "no-such-kind")
	got = Resolve(Shipped(), []config.LibraryPick{mcpPick("atlassian", "")}, []config.StaticToken{odd}, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
	// An entry with no leave-out keeps a confluence-scoped token as a candidate.
	e := Shipped()
	for i := range e {
		if e[i].Name == "atlassian" {
			e[i].Needs.LeaveOut = nil
		}
	}
	got = Resolve(e, []config.LibraryPick{mcpPick("atlassian", "")}, []config.StaticToken{atlTok("atl-c", "confluence-scoped")}, noVersions, "agentbox-env", ResolveEnv{})
	if len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("got %+v", got)
	}
}

// A folder pick adds no server and no skill, and Resolve says nothing about it:
// the session's tool path part composes folders, and gives the one line when
// the entry is gone.
func TestResolveSkipsFolderPicks(t *testing.T) {
	skill := Entry{Name: "tf-review", Kind: KindSkill, Origin: OriginAdded, Source: Source{Type: "git", Repo: "https://github.com/o/r"}, Version: Version{Commit: commitOf('a')}}
	vd := func(Kind, string, string) (string, error) { return "/data/library/x/files", nil }
	picks := []config.LibraryPick{{Kind: "folder", Name: "ops-bin"}, {Kind: "skill", Name: "tf-review"}}
	for name, entries := range map[string][]Entry{
		"the folder is in the library": {folderEntry("ops-bin"), skill},
		"the folder is gone":           {skill},
	} {
		got := Resolve(entries, picks, nil, vd, "agentbox-env", ResolveEnv{})
		if !reflect.DeepEqual(got.Skills, []SkillCopy{{Name: "tf-review", Dir: "/data/library/x/files"}}) {
			t.Errorf("%s: skills = %+v", name, got.Skills)
		}
		if len(got.MCP) != 0 || len(got.Drops) != 0 || len(got.Grants) != 0 || len(got.Plugins) != 0 {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}
