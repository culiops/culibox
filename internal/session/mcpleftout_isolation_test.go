package session

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// #409 with the real bundle provider: what a session leaves out, what the New
// session preview says it would leave out, and where the file lands.

// leftOutMCPFile is an MCP config with four remote servers: two whose hosts a
// token-only binding does not allow, one over http, one on a default host. The
// box image declares them: the host's own servers no longer reach a bundle
// (Library slice 2), and the reach check holds for every remote server.
const leftOutMCPFile = `{"mcpServers":{
	"kb":{"url":"https://mcp.example-kb.com/mcp"},
	"tr":{"type":"http","url":"https://mcp.tracker.example.net/v1"},
	"plain":{"type":"http","url":"http://mcp.plain.example.org/mcp"},
	"ok":{"url":"https://something.amazonaws.com/mcp"}}}`

// egMCPLauncher is mcpLauncher with a websites list (the profile's egress_allow).
type egMCPLauncher struct {
	mcpLauncher
	allow []string
}

func (l egMCPLauncher) EgressFor(string) ([]string, bool) { return slices.Clone(l.allow), false }

func leftOutProvider(t *testing.T) (*bundle.Provider, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	mcpFile := filepath.Join(dir, ".claude.json")
	bm, err := bundle.New(bundle.Options{Source: src, Root: filepath.Join(dir, "bundle"), MCPFile: mcpFile,
		Prober: &countingImageProbe{mcp: leftOutMCPFile}})
	if err != nil {
		t.Fatal(err)
	}
	stateRoot := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	return bundle.NewProvider(bm), stateRoot
}

func spawnLeftOut(t *testing.T, p *bundle.Provider, stateRoot string, allow []string) (*fakeBoxes, *Session) {
	t.Helper()
	l := egMCPLauncher{mcpLauncher: mcpLauncher{tokLauncher: tokLauncherFor(config.RuntimeBox), bin: "claude", acct: account.DefaultResolved("")}, allow: allow}
	l.tokens = []config.StaticToken{plainEntry()}
	m := NewManager(l, nil, 1<<16, time.Minute)
	boxes := &fakeBoxes{}
	m.SetBoxes(boxes)
	m.SetBroker(realFilesHooks{fakeBrokerHooks: &fakeBrokerHooks{}, root: stateRoot})
	m.SetEgress(&fakeEgressHooks{})
	m.SetBundles(p)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "tok", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	return boxes, s
}

func TestPreviewEqualsSpawnLeftOut(t *testing.T) {
	p, stateRoot := leftOutProvider(t)
	_, s := spawnLeftOut(t, p, stateRoot, nil)
	got := codedDrops(s.BundleDrops)
	names := func(ds []bundle.Drop) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Name)
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(names(got), []string{"kb", "plain", "tr"}) {
		t.Fatalf("spawn left out %+v", got)
	}
	preview, err := PreviewMCPLeftOut(p, "claude", account.DefaultResolved(""), s.Bindings())
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		name, host, code string
		port             int
		allowable        bool
	}
	rows := func(ds []bundle.Drop) []row {
		var out []row
		for _, d := range ds {
			out = append(out, row{d.Name, d.Host, d.Code, d.Port, d.Allowable})
		}
		slices.SortFunc(out, func(a, b row) int { return strings.Compare(a.name, b.name) })
		return out
	}
	if a, b := rows(got), rows(preview); !slices.Equal(a, b) {
		t.Fatalf("spawn %+v\npreview %+v", a, b)
	}
}

// The personal-config dir is keyed by the binding hash, which covers the
// websites list: a policy that allows a host writes elsewhere, so a box under
// one policy never reads a file composed under another.
func TestLeftOutFileKeyFollowsPolicy(t *testing.T) {
	p, stateRoot := leftOutProvider(t)
	read := func(boxes *fakeBoxes) (string, string) {
		t.Helper()
		mt := sessionMCPMount(boxes)
		if mt == nil {
			t.Fatalf("no session MCP mount: %+v", boxes.lastRO)
		}
		path := argAfter(boxes.lastArgv, "--mcp-config")
		if !strings.HasPrefix(path, bundle.BoxSessionMCPDir+"/") {
			t.Fatalf("--mcp-config %q", path)
		}
		b, err := os.ReadFile(filepath.Join(mt.Host, strings.TrimPrefix(path, bundle.BoxSessionMCPDir+"/")))
		if err != nil {
			t.Fatal(err)
		}
		return mt.Host, string(b)
	}
	b1, s1 := spawnLeftOut(t, p, stateRoot, nil)
	b2, s2 := spawnLeftOut(t, p, stateRoot, []string{"mcp.example-kb.com"})
	dir1, doc1 := read(b1)
	dir2, doc2 := read(b2)
	if dir1 == dir2 {
		t.Fatalf("two policies share the dir %s", dir1)
	}
	if filepath.Base(dir1) != s1.Bindings().Hash() || filepath.Base(dir2) != s2.Bindings().Hash() {
		t.Fatalf("dirs %s, %s; binding hashes %s, %s", dir1, dir2, s1.Bindings().Hash(), s2.Bindings().Hash())
	}
	if strings.Contains(doc1, `"kb"`) || !strings.Contains(doc2, `"kb"`) {
		t.Fatalf("first:\n%s\nsecond:\n%s", doc1, doc2)
	}
}

// countingImageProbe resolves every command and counts the image lookups: one
// per bundle Ensure. mcp, when set, is the image's own MCP file.
type countingImageProbe struct {
	everythingResolves
	ids atomic.Int32
	mcp string
}

func (p *countingImageProbe) ImageID() (string, error) {
	p.ids.Add(1)
	return "sha256:img", nil
}

func (p *countingImageProbe) Probe(_ string, cmds []string) (bundle.ImageFacts, error) {
	return bundle.ImageFacts{Resolves: p.Resolves(cmds), HasMCP: p.mcp != "", MCP: []byte(p.mcp)}, nil
}

// A bound spawn of the default account builds (or reuses) its bundle once: the
// session MCP config is composed from the grant's own bundle, not a second
// Ensure, with and without token entry servers and whether or not anything is
// left out.
func TestBoundSpawnEnsuresTheBundleOnce(t *testing.T) {
	reachable := `{"mcpServers":{"ok":{"url":"https://something.amazonaws.com/mcp"}}}`
	other := workAccount(false) // does not inherit: no grant, so SessionMCP builds the bundle itself
	for _, tc := range []struct {
		name    string
		mcp     string
		acct    account.Resolved
		tokens  []config.StaticToken
		session bool // --mcp-config is the session's own config
	}{
		{"left out", leftOutMCPFile, account.DefaultResolved(""), []config.StaticToken{plainEntry()}, true},
		{"token entry", leftOutMCPFile, account.DefaultResolved(""), []config.StaticToken{grafanaEntry()}, true},
		{"nothing left out", reachable, account.DefaultResolved(""), []config.StaticToken{plainEntry()}, false},
		{"non-inheriting token entry", leftOutMCPFile, other, []config.StaticToken{grafanaEntry()}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, ".claude")
			if err := os.MkdirAll(src, 0o700); err != nil {
				t.Fatal(err)
			}
			mcpFile := filepath.Join(dir, ".claude.json")
			// The remote servers are the image's: the host's own no longer
			// reach a bundle (Library slice 2).
			probe := &countingImageProbe{mcp: tc.mcp}
			bm, err := bundle.New(bundle.Options{Source: src, Root: filepath.Join(dir, "bundle"), MCPFile: mcpFile, Prober: probe})
			if err != nil {
				t.Fatal(err)
			}
			stateRoot := filepath.Join(dir, "state")
			if err := os.MkdirAll(stateRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			l := egMCPLauncher{mcpLauncher: mcpLauncher{tokLauncher: tokLauncherFor(config.RuntimeBox), bin: "claude", acct: tc.acct}}
			l.tokens = tc.tokens
			m := NewManager(l, nil, 1<<16, time.Minute)
			boxes := &fakeBoxes{}
			m.SetBoxes(boxes)
			m.SetBroker(realFilesHooks{fakeBrokerHooks: &fakeBrokerHooks{}, root: stateRoot})
			m.SetEgress(&fakeEgressHooks{})
			m.SetBundles(bundle.NewProvider(bm))
			s, err := m.Spawn(launcher.SpawnSpec{Agent: "tok", Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill(s.ID) })
			if n := probe.ids.Load(); n != 1 {
				t.Fatalf("%d bundle Ensures (image lookups) for one spawn, want 1", n)
			}
			path := argAfter(boxes.lastArgv, "--mcp-config")
			if own := path != "" && path != "/opt/agent-bundle/mcp.json"; own != tc.session {
				t.Fatalf("--mcp-config %q, want the session's own config: %v", path, tc.session)
			}
		})
	}
}
