package session

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// #409: a bound box session leaves out the remote MCP servers its websites list
// refuses. These tests drive the spawn through the fakes; the real provider's
// half is in mcpleftout_isolation_test.go.

// refusedServers is a composed server set with one remote server a bound box
// cannot reach (its host is not on the list) and one it can (a default host).
// The refused url carries a secret in its query: it must reach no drop or log.
func refusedServers() map[string]any {
	return map[string]any{
		"kb": map[string]any{"url": "https://mcp.example-kb.com/mcp?token=S3CRET"},
		"ok": map[string]any{"url": "https://something.amazonaws.com/mcp"},
	}
}

// allowedServers is the same set with nothing a box cannot reach.
func allowedServers() map[string]any {
	return map[string]any{"ok": map[string]any{"url": "https://something.amazonaws.com/mcp"}}
}

// plainEntry binds the session (a token entry) without declaring an MCP server.
func plainEntry() config.StaticToken {
	e := grafanaEntry()
	e.MCP = nil
	return e
}

var kbDrop = bundle.Drop{Kind: "mcp", Name: "kb", Reason: "mcp.example-kb.com is not allowed",
	Host: "mcp.example-kb.com", Port: 443, Code: "not_allowed", Allowable: true}

func sessionMCPMount(boxes *fakeBoxes) *box.Mount {
	for i := range boxes.lastRO {
		if boxes.lastRO[i].Box == bundle.BoxSessionMCPDir {
			return &boxes.lastRO[i]
		}
	}
	return nil
}

func codedDrops(ds []bundle.Drop) []bundle.Drop {
	var out []bundle.Drop
	for _, d := range ds {
		if d.Code != "" {
			out = append(out, d)
		}
	}
	return out
}

func argvTail(argv []string, n int) []string {
	if n > len(argv) {
		return argv
	}
	return argv[len(argv)-n:]
}

func TestSpawnLeavesOutRefusedRemoteMCP(t *testing.T) {
	logs := captureLog(t)
	m, boxes, hooks := mcpManager(t, "claude", account.DefaultResolved(""), plainEntry())
	b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
	m.SetBundles(b)
	s := spawnTok(t, m)

	want := append([]string{"--mcp-config", "/opt/agent-session-mcp/mcp-deadbeef-u.json", "--settings", "/opt/agent-bundle/settings.json",
		"--setting-sources", "user", "--strict-mcp-config"}, tokNote(plainEntry())...)
	if got := argvTail(boxes.lastArgv, len(want)); !slices.Equal(got, want) {
		t.Fatalf("argv tail = %q, want %q", got, want)
	}
	bk := config.Bindings{Tokens: []config.StaticToken{plainEntry()}}.Hash()
	if !slices.Equal(b.writeKeys, []string{bk + "/deadbeef-u"}) || len(hooks.mcpKeys) != 0 {
		t.Fatalf("bundle writes = %q, binding-dir writes = %q", b.writeKeys, hooks.mcpKeys)
	}
	if doc := b.writeDocs[0]; !strings.Contains(doc, `"ok"`) || strings.Contains(doc, `"kb"`) {
		t.Fatalf("written document = %s", doc)
	}
	if mt := sessionMCPMount(boxes); mt == nil || mt.Optional || mt.Host != "/b/session-mcp/"+bk {
		t.Fatalf("session MCP mount = %+v", mt)
	}
	if !slices.Contains(s.BundleDrops, kbDrop) {
		t.Fatalf("bundle drops = %+v", s.BundleDrops)
	}
	if b.smcpReach == nil {
		t.Fatal("SessionMCP was asked without a reach check")
	}
	if out := logs.String(); !strings.Contains(out, "left out 1 remote MCP server(s)") || !strings.Contains(out, "kb (mcp.example-kb.com, not_allowed)") {
		t.Fatalf("log = %s", out)
	}
}

// C10: a session with nothing to leave out gets today's flags, no file and no
// new mount.
func TestSpawnNothingLeftOutIsByteForByte(t *testing.T) {
	m, boxes, hooks := mcpManager(t, "claude", account.DefaultResolved(""), plainEntry())
	b := &fakeBundles{flags: bundleFlags, smcpServers: allowedServers()}
	m.SetBundles(b)
	s := spawnTok(t, m)
	want := append(slices.Clone(bundleFlags), tokNote(plainEntry())...)
	if got := argvTail(boxes.lastArgv, len(want)); !slices.Equal(got, want) {
		t.Fatalf("argv tail = %q, want %q", got, want)
	}
	if len(b.writeKeys) != 0 || len(hooks.mcpKeys) != 0 {
		t.Fatalf("writes: bundle %q, binding dir %q", b.writeKeys, hooks.mcpKeys)
	}
	if mt := sessionMCPMount(boxes); mt != nil || len(b.mountKeys) != 0 {
		t.Fatalf("a new mount for nothing left out: %+v (asks %q)", mt, b.mountKeys)
	}
	if len(codedDrops(s.BundleDrops)) != 0 {
		t.Fatalf("drops = %+v", s.BundleDrops)
	}
}

func TestSpawnLeftOutOutOfScope(t *testing.T) {
	t.Run("unbound", func(t *testing.T) {
		m, boxes, _ := mcpManager(t, "claude", account.DefaultResolved(""))
		b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
		m.SetBundles(b)
		s, err := m.Spawn(launcher.SpawnSpec{Agent: "plain", Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(s.ID) })
		if b.smcpCalls != 0 {
			t.Fatal("an unbound session asked for an MCP config")
		}
		if got, want := argvTail(boxes.lastArgv, len(bundleFlags)+len(libNote)), append(slices.Clone(bundleFlags), libNote...); !slices.Equal(got, want) {
			t.Fatalf("argv tail = %q", got)
		}
		if sessionMCPMount(boxes) != nil {
			t.Fatal("an unbound box got the session MCP mount")
		}
	})
	t.Run("host runtime", func(t *testing.T) {
		h := newHostFlagHarness(t, true, nil, "mcp-grafana")
		b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
		h.m.SetBundles(b)
		spawnHostFlags(t, h)
		if b.smcpCalls != 0 || len(b.writeKeys) != 0 || len(b.mountKeys) != 0 {
			t.Fatalf("a Host session composed (%d), wrote (%q) or mounted (%q)", b.smcpCalls, b.writeKeys, b.mountKeys)
		}
	})
	t.Run("a shell: the mount, optional, and no flags", func(t *testing.T) {
		m, boxes, hooks := mcpManager(t, "bash", account.DefaultResolved(""), plainEntry())
		b := &fakeBundles{smcpServers: refusedServers()}
		m.SetBundles(b)
		spawnTok(t, m)
		if mt := sessionMCPMount(boxes); mt == nil || !mt.Optional {
			t.Fatalf("shell mount = %+v", mt)
		}
		if slices.Contains(boxes.lastArgv, "--mcp-config") {
			t.Fatalf("a shell got MCP flags: %q", boxes.lastArgv)
		}
		if len(b.writeKeys) != 0 || len(hooks.mcpKeys) != 0 {
			t.Fatalf("a shell wrote: bundle %q, binding dir %q", b.writeKeys, hooks.mcpKeys)
		}
	})
}

func TestSpawnLeftOutNonInheritingAccount(t *testing.T) {
	t.Run("token entry: image servers left out, binding dir", func(t *testing.T) {
		// The fake answers the same servers whatever includeUser says: this pins
		// where the document goes, not what it holds. The content gate (no
		// personal server in a non-inheriting box) is pinned with the real
		// provider by TestTokenMCPNeverLeaksPersonalServersToANonInheritingBox.
		m, boxes, hooks := mcpManager(t, "claude", workAccount(false), grafanaEntry())
		b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
		m.SetBundles(b)
		s := spawnTok(t, m)
		if !slices.Equal(hooks.mcpKeys, []string{"deadbeef-i"}) || len(b.writeKeys) != 0 {
			t.Fatalf("binding-dir writes = %q, bundle writes = %q", hooks.mcpKeys, b.writeKeys)
		}
		if strings.Contains(hooks.mcpDocs[0], `"kb"`) {
			t.Fatalf("document = %s", hooks.mcpDocs[0])
		}
		if sessionMCPMount(boxes) != nil || len(b.mountKeys) != 0 {
			t.Fatal("a non-inheriting box got the personal config mount")
		}
		if !slices.Contains(s.BundleDrops, kbDrop) {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}
	})
	t.Run("no token MCP: no CuliBox MCP config, nothing to leave out", func(t *testing.T) {
		m, boxes, hooks := mcpManager(t, "claude", workAccount(false), plainEntry())
		b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
		m.SetBundles(b)
		spawnTok(t, m)
		if b.smcpCalls != 0 || len(hooks.mcpKeys) != 0 || len(b.writeKeys) != 0 {
			t.Fatalf("calls %d, writes %q / %q", b.smcpCalls, hooks.mcpKeys, b.writeKeys)
		}
		if slices.Contains(boxes.lastArgv, "--mcp-config") || slices.Contains(boxes.lastArgv, "--strict-mcp-config") {
			t.Fatalf("argv = %q", boxes.lastArgv)
		}
	})
}

func TestSpawnLeftOutWithTokenEntries(t *testing.T) {
	m, boxes, hooks := mcpManager(t, "claude", account.DefaultResolved(""), grafanaEntry())
	settingsDrop := bundle.Drop{Kind: "settings", Name: "hooks", Reason: "x"}
	b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers(), drops: []bundle.Drop{settingsDrop}}
	m.SetBundles(b)
	s := spawnTok(t, m)
	if len(b.writeKeys) != 1 || len(hooks.mcpKeys) != 0 {
		t.Fatalf("writes: bundle %q, binding dir %q", b.writeKeys, hooks.mcpKeys)
	}
	if len(b.smcpEntries) != 1 || b.smcpEntries[0].Server != "grafana" {
		t.Fatalf("entries = %+v", b.smcpEntries)
	}
	if !slices.Contains(s.BundleDrops, kbDrop) || !slices.Contains(s.BundleDrops, settingsDrop) {
		t.Fatalf("drops = %+v", s.BundleDrops)
	}
	if got := argAfter(boxes.lastArgv, "--mcp-config"); got != "/opt/agent-session-mcp/mcp-deadbeef-u.json" {
		t.Fatalf("--mcp-config %q", got)
	}
	if mt := sessionMCPMount(boxes); mt == nil || mt.Optional {
		t.Fatalf("mount = %+v", mt)
	}
}

// C7: a spawn into a live box started without the session MCP mount keeps the
// shared bundle's config, and so its servers, for that session. Never refused.
func TestSpawnLeftOutLiveBoxWithoutMount(t *testing.T) {
	t.Run("live without it: kept, one line", func(t *testing.T) {
		logs := captureLog(t)
		m, boxes, _ := mcpManager(t, "claude", account.DefaultResolved(""), plainEntry())
		boxes.liveWithout = true
		b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
		m.SetBundles(b)
		s := spawnTok(t, m)
		if got := argAfter(boxes.lastArgv, "--mcp-config"); got != "/opt/agent-bundle/mcp.json" {
			t.Fatalf("--mcp-config %q", got)
		}
		want := append(slices.Clone(bundleFlags), tokNote(plainEntry())...)
		if got := argvTail(boxes.lastArgv, len(want)); !slices.Equal(got, want) {
			t.Fatalf("argv tail = %q, want %q", got, want)
		}
		if sessionMCPMount(boxes) != nil {
			t.Fatalf("the mount is still asked for: %+v", boxes.lastRO)
		}
		if len(codedDrops(s.BundleDrops)) != 0 {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}
		var lines []string
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, "started without the session MCP mount") {
				lines = append(lines, l)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "1 remote MCP server") {
			t.Fatalf("log = %s", logs.String())
		}
		if strings.Contains(logs.String(), "left out 1 remote MCP server") {
			t.Fatalf("a kept server was logged as left out: %s", logs.String())
		}
		// Only the session MCP mount goes: the rest is what the same spawn into a
		// box that can take the mount asks for, minus that one.
		base, baseBoxes, _ := mcpManager(t, "claude", account.DefaultResolved(""), plainEntry())
		base.SetBundles(&fakeBundles{flags: bundleFlags, smcpServers: refusedServers()})
		spawnTok(t, base)
		wantRO := slices.DeleteFunc(slices.Clone(baseBoxes.lastRO), func(mt box.Mount) bool { return mt.Box == bundle.BoxSessionMCPDir })
		if len(wantRO) == len(baseBoxes.lastRO) || !reflect.DeepEqual(boxes.lastRO, wantRO) {
			t.Fatalf("mounts = %+v\nwant %+v", boxes.lastRO, wantRO)
		}
	})
	t.Run("not live without it: the mount is required", func(t *testing.T) {
		m, boxes, _ := mcpManager(t, "claude", account.DefaultResolved(""), plainEntry())
		m.SetBundles(&fakeBundles{flags: bundleFlags, smcpServers: refusedServers()})
		spawnTok(t, m)
		if mt := sessionMCPMount(boxes); mt == nil || mt.Optional {
			t.Fatalf("mount = %+v", mt)
		}
	})
	t.Run("token MCP keeps today's required mount", func(t *testing.T) {
		m, boxes, _ := mcpManager(t, "claude", account.DefaultResolved(""), grafanaEntry())
		boxes.liveWithout = true
		m.SetBundles(&fakeBundles{flags: bundleFlags, smcpServers: refusedServers()})
		spawnTok(t, m)
		if mt := sessionMCPMount(boxes); mt == nil || mt.Optional {
			t.Fatalf("mount = %+v", mt)
		}
		if got := argAfter(boxes.lastArgv, "--mcp-config"); got != "/opt/agent-session-mcp/mcp-deadbeef-u.json" {
			t.Fatalf("--mcp-config %q", got)
		}
	})
}

func TestSpawnLeftOutRestartRecomputes(t *testing.T) {
	l := mcpLauncher{tokLauncher: tokLauncherFor(config.RuntimeBox), bin: "claude", acct: account.DefaultResolved("")}
	l.argv = []string{"sh", "-c", "exit 0"}
	l.tokens = []config.StaticToken{plainEntry()}
	m := NewManager(l, nil, 1<<16, time.Minute)
	m.SetBoxes(&fakeBoxes{})
	m.SetBroker(&fakeBrokerHooks{})
	m.SetEgress(&fakeEgressHooks{})
	b := &fakeBundles{flags: bundleFlags, smcpServers: refusedServers()}
	m.SetBundles(b)
	old := exitedSession(t, m, launcher.SpawnSpec{Agent: "tok", Cwd: t.TempDir()})
	if !slices.Contains(old.BundleDrops, kbDrop) {
		t.Fatalf("first spawn drops = %+v", old.BundleDrops)
	}
	b.smcpServers = allowedServers()
	ns, err := m.Restart(old.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(ns.ID) })
	if len(codedDrops(ns.BundleDrops)) != 0 {
		t.Fatalf("restarted drops = %+v", ns.BundleDrops)
	}
}

func TestSpawnLeftOutNoURLAnywhere(t *testing.T) {
	logs := captureLog(t)
	m, _, _ := mcpManager(t, "claude", account.DefaultResolved(""), plainEntry())
	m.SetBundles(&fakeBundles{flags: bundleFlags, smcpServers: refusedServers()})
	s := spawnTok(t, m)
	raw, err := json.Marshal(s.BundleDrops)
	if err != nil {
		t.Fatal(err)
	}
	if len(codedDrops(s.BundleDrops)) == 0 {
		t.Fatal("nothing was left out")
	}
	for _, bad := range []string{"S3CRET", "/mcp?", "https://"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("drops carry %q: %s", bad, raw)
		}
		if strings.Contains(logs.String(), bad) {
			t.Fatalf("log carries %q: %s", bad, logs.String())
		}
	}
}

// The real box layer answers the C7 question: without this the fallback would
// never run and a live box without the mount would refuse the spawn.
var _ LiveMountChecker = (*box.Manager)(nil)

// D2: when leaving servers out is the only reason for a session config, a
// failure to prepare it leaves them in, as before #409: never a refusal.
func TestSpawnLeftOutFailureFailsOpen(t *testing.T) {
	boom := errors.New("boom: {\"kb\":{\"url\":\"https://mcp.example-kb.com/mcp?token=S3CRET\"}}")
	cases := []struct {
		name string
		bin  string
		b    *fakeBundles
	}{
		{"compose", "claude", &fakeBundles{flags: bundleFlags, smcpServers: refusedServers(), smcpErr: boom}},
		{"write", "claude", &fakeBundles{flags: bundleFlags, smcpServers: refusedServers(), writeErr: boom}},
		{"mount", "claude", &fakeBundles{flags: bundleFlags, smcpServers: refusedServers(), mountErr: boom}},
		{"shell compose", "bash", &fakeBundles{smcpServers: refusedServers(), smcpErr: boom}},
		{"shell mount", "bash", &fakeBundles{smcpServers: refusedServers(), mountErr: boom}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logs := captureLog(t)
			m, boxes, hooks := mcpManager(t, c.bin, account.DefaultResolved(""), plainEntry())
			m.SetBundles(c.b)
			s := spawnTok(t, m)
			if c.bin == "claude" {
				want := append(slices.Clone(bundleFlags), tokNote(plainEntry())...)
				if got := argvTail(boxes.lastArgv, len(want)); !slices.Equal(got, want) {
					t.Fatalf("argv tail = %q, want %q", got, want)
				}
			} else if slices.Contains(boxes.lastArgv, "--mcp-config") {
				t.Fatalf("a shell got MCP flags: %q", boxes.lastArgv)
			}
			if mt := sessionMCPMount(boxes); mt != nil {
				t.Fatalf("session MCP mount = %+v", mt)
			}
			if len(codedDrops(s.BundleDrops)) != 0 || len(hooks.mcpKeys) != 0 {
				t.Fatalf("drops %+v, binding-dir writes %q", s.BundleDrops, hooks.mcpKeys)
			}
			out := logs.String()
			if !strings.Contains(out, "could not prepare the session MCP config") {
				t.Fatalf("log = %s", out)
			}
			for _, bad := range []string{"boom", "S3CRET", "https://"} {
				if strings.Contains(out, bad) {
					t.Fatalf("log carries %q: %s", bad, out)
				}
			}
		})
	}
	t.Run("the token path still refuses", func(t *testing.T) {
		m, boxes, _ := mcpManager(t, "claude", account.DefaultResolved(""), grafanaEntry())
		m.SetBundles(&fakeBundles{flags: bundleFlags, mountErr: errors.New("disk full")})
		_, err := m.Spawn(launcher.SpawnSpec{Agent: "tok", Cwd: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "spawn tok: preparing token MCP servers: disk full") {
			t.Fatalf("err = %v", err)
		}
		if boxes.wraps != 0 {
			t.Fatal("a box was started for a refused spawn")
		}
	})
}

func TestMCPFallbackApplyAnchorsOnTheFlag(t *testing.T) {
	const p, bp = "/opt/agent-session-mcp/mcp-x.json", "/opt/agent-bundle/mcp.json"
	f := &mcpFallback{path: p, bundlePath: bp}
	in := []string{"claude", "--append-system-prompt", p, "--mcp-config", p, "--strict-mcp-config"}
	got := f.apply(in)
	want := []string{"claude", "--append-system-prompt", p, "--mcp-config", bp, "--strict-mcp-config"}
	if !slices.Equal(got, want) {
		t.Fatalf("apply = %q, want %q", got, want)
	}
	if in[4] != p {
		t.Fatal("apply modified its input")
	}
	other := []string{"claude", "--mcp-config", "/elsewhere.json", p}
	if got := f.apply(other); !slices.Equal(got, other) {
		t.Fatalf("a --mcp-config naming another file was changed: %q", got)
	}
	if got := f.apply([]string{"claude", p}); !slices.Equal(got, []string{"claude", p}) {
		t.Fatalf("no flag: %q", got)
	}
}

// fakePreviewer records whether the preview was asked, and with what.
type fakePreviewer struct {
	calls       int
	includeUser bool
	entries     []bundle.EntryServer
	reach       bundle.Reach
}

func (f *fakePreviewer) PreviewMCP(includeUser bool, entries []bundle.EntryServer, reach bundle.Reach) ([]bundle.Drop, error) {
	f.calls++
	f.includeUser, f.entries, f.reach = includeUser, entries, reach
	return []bundle.Drop{kbDrop}, nil
}

func TestPreviewMCPLeftOutAnswersNilOutOfScope(t *testing.T) {
	bound := config.Bindings{Tokens: []config.StaticToken{plainEntry()}}
	cases := []struct {
		name string
		bin  string
		acct account.Resolved
		bs   config.Bindings
	}{
		{"unbound", "claude", account.DefaultResolved(""), config.Bindings{}},
		{"shell", "bash", account.DefaultResolved(""), bound},
		{"non-inheriting, no entry server", "claude", workAccount(false), bound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &fakePreviewer{}
			got, err := PreviewMCPLeftOut(p, c.bin, c.acct, c.bs)
			if err != nil || got != nil || p.calls != 0 {
				t.Fatalf("got %+v, %v; previewer asked %d times", got, err, p.calls)
			}
		})
	}
	t.Run("nil source", func(t *testing.T) {
		got, err := PreviewMCPLeftOut(nil, "claude", account.DefaultResolved(""), bound)
		if err != nil || got != nil {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("in scope: asked with the account gate and a reach check", func(t *testing.T) {
		p := &fakePreviewer{}
		got, err := PreviewMCPLeftOut(p, "claude", account.DefaultResolved(""), bound)
		if err != nil || !slices.Equal(got, []bundle.Drop{kbDrop}) || p.calls != 1 || !p.includeUser || p.reach == nil || len(p.entries) != 0 {
			t.Fatalf("got %+v, %v; previewer %+v", got, err, p)
		}
		w := &fakePreviewer{}
		bs := config.Bindings{Tokens: []config.StaticToken{grafanaEntry()}}
		if _, err := PreviewMCPLeftOut(w, "claude", workAccount(false), bs); err != nil || w.calls != 1 || w.includeUser || len(w.entries) != 1 {
			t.Fatalf("non-inheriting with an entry server: %v; previewer %+v", err, w)
		}
	})
}
