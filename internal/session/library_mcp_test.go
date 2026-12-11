package session

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// envLibLauncher is libLauncher with the profile's own env, which the spawn
// strips or keeps.
type envLibLauncher struct {
	libLauncher
	env []string
}

func (l envLibLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	argv, env, err := l.libLauncher.Build(spec)
	return argv, append(env, l.env...), err
}

// kbStoreTok is the token entry bearerKB names, in the encrypted store, for
// its host on 443. It is a Library token, never bound to the project.
func kbStoreTok() config.StaticToken {
	return config.StaticToken{Name: "kb-tok", Value: config.KeyRef{Type: "store", ID: "v1"}, Env: []string{"KB_TOKEN"},
		Egress: []config.TokenEgress{{Host: "kb.example.com"}}}
}

// bearerRig is libManager with the bearer entry kb in the Library and its
// token in the token list, and the profile's own env. bundles nil: no bundle.
func bearerRig(t *testing.T, bundles *fakeBundles, picks []config.LibraryPick, profileEnv []string, bound ...config.StaticToken) libRig {
	t.Helper()
	r := libManager(t, "claude", account.DefaultResolved(""), bundles, picks, bound...)
	r.lib.mu.Lock()
	r.lib.entries = append(r.lib.entries, bearerKB())
	r.lib.tokens = []config.StaticToken{kbStoreTok()}
	r.lib.mu.Unlock()
	if len(profileEnv) > 0 {
		l := r.m.launcher.(libLauncher)
		r.m.launcher = envLibLauncher{libLauncher: l, env: profileEnv}
	}
	return r
}

// spawnAs spawns profile agent ("plain" unbound, "tok" with tokens).
func (r libRig) spawnAs(t *testing.T, agent string) *Session {
	t.Helper()
	s, err := r.m.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	return s
}

// envValues is every value env sets for name, in order.
func envValues(env []string, name string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func mountAt(ms []box.Mount, dest string) []box.Mount {
	var out []box.Mount
	for _, m := range ms {
		if m.Box == dest {
			out = append(out, m)
		}
	}
	return out
}

func kbGrant() config.LibraryGrant {
	e := bearerKB()
	return config.LibraryGrant{Name: "kb", URL: e.Source.URL, Host: "kb.example.com", Token: "kb-tok", Added: e.Added.At}
}

// noBrokerOf checks that a spawn gave the box nothing of the broker: no env,
// no socket held, no grants.
func noBrokerOf(t *testing.T, r libRig, s *Session) {
	t.Helper()
	if v := slices.Concat(envValues(r.boxes.lastEnv, "AGENTBOX_BROKER"), envValues(r.boxes.lastEnv, "AGENTBOX_BROKER_TOKEN")); len(v) != 0 {
		t.Fatalf("broker env %q", v)
	}
	if got := mountAt(r.boxes.lastRO, box.BrokerMountDest); len(got) != 0 {
		t.Fatalf("socket mount %+v", got)
	}
	acq, _, rel := r.broker.boxSockets()
	if len(acq) != len(rel) {
		t.Fatalf("socket held: acquired %q released %q", acq, rel)
	}
	if len(s.Library) != 0 || s.BrokerNonce != "" {
		t.Fatalf("grants %+v nonce %q", s.Library, s.BrokerNonce)
	}
}

// A project with no credentials and one Library entry that needs a token gets
// the broker for that entry alone: the pipe server in its own config, the
// broker's address and its token in the env (a profile's own AWS_PROFILE
// kept), the box's socket as an optional mount, and the grant. It stays an
// unbound session: open egress, the box key of the same project without the
// entry, Bindings().Any() false (R28).
func TestSpawnBearerOnlyGetsBroker(t *testing.T) {
	picks := []config.LibraryPick{pick("mcp", "kb")}
	profileEnv := []string{"AWS_PROFILE=mine", "AWS_REGION=eu-west-1", "AGENTBOX_BROKER=unix:///elsewhere", "AGENTBOX_BROKER_TOKEN=forged"}
	r := bearerRig(t, nil, picks, profileEnv)
	r.m.SetEgressAll(true) // as serve sets it: every box is behind the egress proxy
	s := r.spawnAs(t, "plain")

	argv := r.boxes.lastArgv
	if argAfter(argv, "--mcp-config") != libDir(s.ID)+"/mcp.json" || count(argv, "--mcp-config") != 1 {
		t.Fatalf("argv = %q", argv)
	}
	raw, err := os.ReadFile(filepath.Join(r.folder(s.ID), "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	kb := r.readLibDoc(t, s.ID)["kb"]
	if kb["command"] != "node" || !reflect.DeepEqual(kb["args"], []any{bundle.BoxLibraryDir + "/agentbox-mcp.js", "kb"}) {
		t.Fatalf("kb = %v", kb)
	}
	// (f) The broker env is never in the server's env block: the agent passes
	// its own env to a command server (design 17.5).
	if _, ok := kb["env"]; ok || strings.Contains(string(raw), "AGENTBOX") || strings.Contains(string(raw), "tok-") {
		t.Fatalf("the config carries broker env: %s", raw)
	}

	env := r.boxes.lastEnv
	if got := envValues(env, "AGENTBOX_BROKER"); !slices.Equal(got, []string{"unix:///opt/agentbox-sock/broker.sock"}) {
		t.Fatalf("AGENTBOX_BROKER = %q", got)
	}
	if got := envValues(env, "AGENTBOX_BROKER_TOKEN"); !slices.Equal(got, []string{"tok-" + s.ID + "." + s.BrokerNonce}) || s.BrokerNonce == "" {
		t.Fatalf("AGENTBOX_BROKER_TOKEN = %q (nonce %q)", got, s.BrokerNonce)
	}
	// R15: only the broker's two names are stripped from an unbound session.
	if !slices.Equal(envValues(env, "AWS_PROFILE"), []string{"mine"}) || !slices.Equal(envValues(env, "AWS_REGION"), []string{"eu-west-1"}) {
		t.Fatalf("the profile's AWS env did not survive: %q", env)
	}

	sock := mountAt(r.boxes.lastRO, box.BrokerMountDest)
	if len(sock) != 1 || !sock[0].Optional || sock[0].Host != "/state/broker/b/"+libBoxName {
		t.Fatalf("socket mount %+v", sock)
	}
	if got := mountAt(r.boxes.lastRO, "/opt/agentbox"); len(got) != 0 {
		t.Fatalf("a binding dir is mounted: %+v", got)
	}
	if acq, _, _ := r.broker.boxSockets(); !slices.Equal(acq, []string{libBoxName}) {
		t.Fatalf("acquired %q", acq)
	}
	if _, _, boxFor := r.broker.calls(); boxFor != 0 {
		t.Fatalf("BoxFor called %d times for an unbound session", boxFor)
	}
	if !slices.Equal(s.Library, []config.LibraryGrant{kbGrant()}) {
		t.Fatalf("grants %+v", s.Library)
	}

	// Still unbound everywhere else.
	if s.Bindings().Any() {
		t.Fatal("Bindings().Any() is true for a bearer-only session")
	}
	if in := s.Info(); in.Egress != "open" {
		t.Fatalf("egress mode %q, want open", in.Egress)
	}
	key := r.boxes.lastKey
	if key.Binding != "" {
		t.Fatalf("box key binding %q", key.Binding)
	}
	r.lib.mu.Lock()
	r.lib.picks = nil
	r.lib.mu.Unlock()
	r.spawnAs(t, "plain")
	if !reflect.DeepEqual(r.boxes.lastKey, key) {
		t.Fatalf("box key %+v\nwithout the entry %+v", key, r.boxes.lastKey)
	}
}

// A live box started without the broker socket mount cannot reach the broker:
// the entry is left out as not available in this box, the socket is given
// back, and the spawn goes on. With another Library server the session keeps
// its own config without the pipe; with none it goes back to the no-Library
// args.
func TestSpawnBearerLiveBoxWithoutSocket(t *testing.T) {
	t.Run("with another server", func(t *testing.T) {
		r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb"), pick("mcp", "docs-kb")}, nil)
		r.boxes.liveWithoutPaths = []string{box.BrokerMountDest}
		s := r.spawnAs(t, "plain")
		noBrokerOf(t, r, s)
		if acq, _, _ := r.broker.boxSockets(); len(acq) != 1 {
			t.Fatalf("acquired %q: the live check runs on a held socket", acq)
		}
		doc := r.readLibDoc(t, s.ID)
		if doc["kb"] != nil || doc["docs-kb"] == nil {
			t.Fatalf("doc = %v", doc)
		}
		if argAfter(r.boxes.lastArgv, "--mcp-config") != libDir(s.ID)+"/mcp.json" {
			t.Fatalf("argv = %q", r.boxes.lastArgv)
		}
		if want := []bundle.Drop{notInThisBox("mcp", "kb")}; !slices.Equal(codedDrops(s.BundleDrops), want) {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}
		if note := noteOf(t, r.boxes.lastArgv); strings.Contains(note, "kb,") || !strings.Contains(note, "docs-kb") {
			t.Fatalf("note = %q", note)
		}
	})
	t.Run("alone", func(t *testing.T) {
		base := bearerRig(t, nil, nil, nil)
		base.spawnAs(t, "plain")
		r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
		r.boxes.liveWithoutPaths = []string{box.BrokerMountDest}
		s := r.spawnAs(t, "plain")
		noBrokerOf(t, r, s)
		if !slices.Equal(r.boxes.lastArgv, base.boxes.lastArgv) {
			t.Fatalf("argv = %q\nwant %q", r.boxes.lastArgv, base.boxes.lastArgv)
		}
		if want := []bundle.Drop{notInThisBox("mcp", "kb")}; !slices.Equal(s.BundleDrops, want) {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}
		if got := r.boxFolderEntries(t); slices.Contains(got, s.ID) {
			t.Fatalf("a folder was written: %q", got)
		}
	})
	t.Run("alone, with a bundle", func(t *testing.T) {
		base := bearerRig(t, libBundles(), nil, nil)
		base.spawnAs(t, "plain")
		r := bearerRig(t, libBundles(), []config.LibraryPick{pick("mcp", "kb")}, nil)
		r.boxes.liveWithoutPaths = []string{box.BrokerMountDest}
		s := r.spawnAs(t, "plain")
		noBrokerOf(t, r, s)
		if !slices.Equal(r.boxes.lastArgv, base.boxes.lastArgv) {
			t.Fatalf("argv = %q\nwant %q", r.boxes.lastArgv, base.boxes.lastArgv)
		}
		if want := []bundle.Drop{notInThisBox("mcp", "kb")}; !slices.Equal(codedDrops(s.BundleDrops), want) {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}
	})
	t.Run("socket refused", func(t *testing.T) {
		r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
		r.broker.acquireErr = os.ErrPermission
		s := r.spawnAs(t, "plain")
		noBrokerOf(t, r, s)
		if want := []bundle.Drop{notInThisBox("mcp", "kb")}; !slices.Equal(s.BundleDrops, want) {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}
	})
}

// Without a broker the entry is left out (Task 7) and nothing of the broker
// reaches the box; never a refusal.
func TestSpawnBearerNoBroker(t *testing.T) {
	r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
	r.m.SetBroker(nil)
	s := r.spawnAs(t, "plain")
	noBrokerOf(t, r, s)
	if acq, _, _ := r.broker.boxSockets(); len(acq) != 0 {
		t.Fatalf("acquired %q", acq)
	}
	if want := []bundle.Drop{notInThisBox("mcp", "kb")}; !slices.Equal(s.BundleDrops, want) {
		t.Fatalf("drops = %+v", s.BundleDrops)
	}
}

// A bound project with the entry keeps its own broker env and socket and only
// adds the grant: one token, one address, one socket, required as before.
func TestSpawnBoundPlusBearer(t *testing.T) {
	r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil, grafanaTok(t))
	s := r.spawnAs(t, "tok")
	env := r.boxes.lastEnv
	if len(envValues(env, "AGENTBOX_BROKER_TOKEN")) != 1 || len(envValues(env, "AGENTBOX_BROKER")) != 1 {
		t.Fatalf("env = %q", env)
	}
	if acq, _, _ := r.broker.boxSockets(); len(acq) != 1 {
		t.Fatalf("acquired %q", acq)
	}
	sock := mountAt(r.boxes.lastRO, box.BrokerMountDest)
	if len(sock) != 1 || sock[0].Optional {
		t.Fatalf("socket mount %+v: a bound box requires it", sock)
	}
	if !s.Bindings().Any() || !slices.Equal(s.Library, []config.LibraryGrant{kbGrant()}) {
		t.Fatalf("grants %+v", s.Library)
	}
	if r.readLibDoc(t, s.ID)["kb"]["command"] != "node" {
		t.Fatal("no pipe server")
	}
}

// (b) A grant is only for a name whose final server is still the pipe: the
// image's server of the same name replaces it, and then the session gets no
// grant and no broker.
func TestSpawnBearerReplacedGetsNoGrant(t *testing.T) {
	b := libBundles()
	b.libImage["kb"] = map[string]any{"type": "stdio", "command": "kb-image-server"}
	for _, picks := range [][]config.LibraryPick{
		{pick("mcp", "kb")},
		{pick("mcp", "kb"), pick("mcp", "docs-kb")}, // the session keeps its own config
	} {
		r := bearerRig(t, b, picks, nil)
		s := r.spawnAs(t, "plain")
		noBrokerOf(t, r, s)
		if acq, _, _ := r.broker.boxSockets(); len(acq) != 0 {
			t.Fatalf("%d picks: acquired %q", len(picks), acq)
		}
		if len(picks) == 2 {
			if doc := r.readLibDoc(t, s.ID); doc["kb"]["command"] != "kb-image-server" || doc["docs-kb"] == nil {
				t.Fatalf("doc = %v", doc)
			}
		}
	}
}

// (c) A box without the Library mount takes the Library fallback: no grant,
// and the socket taken for it is given back.
func TestSpawnBearerLibraryFallbackHasNoGrant(t *testing.T) {
	r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
	r.boxes.liveWithoutPaths = []string{bundle.BoxLibraryDir}
	s := r.spawnAs(t, "plain")
	noBrokerOf(t, r, s)
	if want := []bundle.Drop{notInThisBox("mcp", "kb")}; !slices.Equal(s.BundleDrops, want) {
		t.Fatalf("drops = %+v", s.BundleDrops)
	}
}

// A failed spawn gives the socket back.
func TestSpawnBearerFailureReleasesSocket(t *testing.T) {
	r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
	r.boxes.wrapErr = os.ErrDeadlineExceeded
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "plain", Cwd: t.TempDir()}); err == nil {
		t.Fatal("spawn succeeded")
	}
	if acq, _, rel := r.broker.boxSockets(); len(acq) != 1 || !slices.Equal(acq, rel) {
		t.Fatalf("acquired %q released %q", acq, rel)
	}
}

// The grants survive a restart: written to the sidecar as library_remote, read
// back, and the restored session's box gets its socket back. A record from
// before reads as none.
func TestSessionLibraryGrantsPersist(t *testing.T) {
	r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := r.m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	s := r.spawnAs(t, "plain")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]map[string]json.RawMessage
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	var got []config.LibraryGrant
	if err := json.Unmarshal(file[s.ID]["library_remote"], &got); err != nil || !slices.Equal(got, []config.LibraryGrant{kbGrant()}) {
		t.Fatalf("library_remote = %s (%v)", file[s.ID]["library_remote"], err)
	}
	md := r.m.sidecar.all()[s.ID]

	be := newFakeBackend()
	be.seedLive(s.ID)
	be.seedLive("old-2")
	m2 := NewManager(tieredLauncher{argv: []string{"true"}, runtime: config.RuntimeBox}, be, 1<<16, time.Minute)
	if err := m2.SetSidecarPath(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	m2.sidecar.put(s.ID, md)
	m2.sidecar.put("old-2", sessionMeta{Agent: "plain", Cwd: t.TempDir(), Created: time.Now(), Runtime: config.RuntimeBox, Box: "ab-box-old000000000"})
	hooks := &fakeBrokerHooks{}
	m2.SetBoxes(&fakeBoxes{})
	m2.SetBroker(hooks)
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, adopted, _ := hooks.boxSockets(); !slices.Equal(adopted, []string{libBoxName}) {
		t.Fatalf("adopted %q, want only the bearer session's box", adopted)
	}
	got2, ok := m2.Get(s.ID)
	if !ok || !slices.Equal(got2.Library, []config.LibraryGrant{kbGrant()}) || got2.BrokerNonce != s.BrokerNonce {
		t.Fatalf("restored %+v", got2)
	}
	if old, ok := m2.Get("old-2"); !ok || old.Library != nil {
		t.Fatalf("old record: %+v", old)
	}
	if err := m2.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, rel := hooks.boxSockets(); !slices.Equal(rel, []string{libBoxName}) {
		t.Fatalf("released %q", rel)
	}
	if !hooks.forgotten(s.ID) {
		t.Fatal("the restored session was not forgotten")
	}
}

// (d) A session whose only broker need is its Library grants is forgotten by
// the broker when it ends, so its open MCP streams end; an unbound session
// without grants is not.
func TestBrokerForgetEndsBearerOnlySession(t *testing.T) {
	r := bearerRig(t, nil, []config.LibraryPick{pick("mcp", "kb")}, nil)
	s := r.spawnAs(t, "plain")
	if err := r.m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if !r.broker.forgotten(s.ID) {
		t.Fatal("a bearer-only session was not forgotten")
	}
	if _, _, rel := r.broker.boxSockets(); !slices.Equal(rel, []string{libBoxName}) {
		t.Fatalf("released %q", rel)
	}

	r.lib.mu.Lock()
	r.lib.picks = nil
	r.lib.mu.Unlock()
	s2 := r.spawnAs(t, "plain")
	if err := r.m.Kill(s2.ID); err != nil {
		t.Fatal(err)
	}
	if r.broker.forgotten(s2.ID) {
		t.Fatal("an unbound session without grants was forgotten")
	}
}

func TestNeedsBroker(t *testing.T) {
	g := []config.LibraryGrant{kbGrant()}
	bound := config.Bindings{Tokens: []config.StaticToken{kbStoreTok()}}
	for _, tc := range []struct {
		bs     config.Bindings
		grants []config.LibraryGrant
		want   bool
	}{
		{config.Bindings{}, nil, false},
		{config.Bindings{}, g, true},
		{bound, nil, true},
		{bound, g, true},
		{config.Bindings{EgressOpen: true}, nil, false},
	} {
		if got := needsBroker(tc.bs, tc.grants); got != tc.want {
			t.Errorf("needsBroker(%+v, %d grants) = %v", tc.bs, len(tc.grants), got)
		}
	}
}
