package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/extraca"
	"github.com/culiops/culibox/internal/proxyline"
	"github.com/culiops/culibox/internal/vmshares"
)

// spawnClient is the smallest box.Client that lets a real box.Manager.Wrap run
// to its `docker run`: it records every --mount of that run and answers the
// calls Wrap makes on the way (the CA bundle's image inspect, create, cp and rm;
// the memory probe; the in-box identity check, which it runs as the host's own
// stat). Nothing here mounts anything: the point is the argv.
type spawnClient struct {
	mu      sync.Mutex
	runs    [][]string
	running map[string]bool
}

func (c *spawnClient) Run(_ context.Context, args []string) (string, error) {
	switch {
	case len(args) >= 2 && args[0] == "image" && args[1] == "inspect":
		return "sha256:" + strings.Repeat("a", 64), nil
	case len(args) > 0 && args[0] == "create":
		return strings.Repeat("b", 64), nil
	case len(args) > 0 && args[0] == "cp":
		// docker cp <cid>:<in-box path> <host path>
		return "", os.WriteFile(args[len(args)-1], []byte("-----BEGIN CERTIFICATE-----\nbase\n-----END CERTIFICATE-----\n"), 0o600)
	case len(args) > 0 && args[0] == "rm":
		return "", nil
	case len(args) > 0 && args[0] == "run":
		c.mu.Lock()
		defer c.mu.Unlock()
		c.runs = append(c.runs, args)
		for i, a := range args {
			if a == "--name" && i+1 < len(args) {
				c.running[args[i+1]] = true
			}
		}
		return strings.Repeat("c", 64), nil
	}
	return "", errors.New("spawnClient: unexpected run " + strings.Join(args, " "))
}

func (c *spawnClient) Stdout(_ context.Context, args []string) (string, error) {
	if strings.Join(args, " ") == "info --format {{.MemTotal}}" {
		return "8589934592", nil
	}
	// docker exec <name> /usr/bin/stat -c <fmt> -- <paths>: the host's stat gives the
	// same identities the box would, because the folders are bind mounts of these.
	if len(args) > 6 && args[0] == "exec" && args[2] == "/usr/bin/stat" {
		out, err := exec.Command("stat", append([]string{"-c", args[4], "--"}, args[6:]...)...).Output()
		return strings.TrimRight(string(out), "\n"), err
	}
	return "", errors.New("spawnClient: unexpected stdout " + strings.Join(args, " "))
}

func (c *spawnClient) Inspect(_ context.Context, name string) (box.State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[name] {
		return box.StateRunning, nil
	}
	return box.StateMissing, nil
}

func (c *spawnClient) ListBoxes(context.Context, string) ([]box.BoxInfo, error) { return nil, nil }
func (c *spawnClient) ListByLabel(context.Context, string) ([]string, error)    { return nil, nil }
func (c *spawnClient) Stop(context.Context, string) error                       { return nil }
func (c *spawnClient) HasRuntime(context.Context, string) (bool, error)         { return false, nil }
func (c *spawnClient) InspectMounts(context.Context, string) (box.State, []string, box.BoxLabels, error) {
	return box.StateMissing, nil, box.BoxLabels{}, nil
}
func (c *spawnClient) BindSource(context.Context, string, string) (string, error) { return "", nil }
func (c *spawnClient) BindSources(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

// InitProcess is only asked of a box found running; this client never has one.
func (c *spawnClient) InitProcess(context.Context, string) (int, string, error) {
	return 0, "", errors.New("spawnClient: no box is found running")
}

func testCASetForArgv(t *testing.T) extraca.Set {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "argv-test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := extraca.Load([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func writeArgvFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// #438, by construction: drive a real box.Manager.Wrap with every optional mount
// a boxed spawn can carry turned on (the Library folder, the bundle with its
// plugin snapshots, CLAUDE.md imports and personal MCP folder, the broker's binding
// and socket folders, the CA bundle, the profile's conversations and kept folders,
// the playwright out folder), then check the `docker run` argv itself: every
// --mount source under the data root must lie inside a boxvm.DataMounts entry,
// because on macOS the VM sees only those. A new bind a spawn adds under the data
// root fails here without anyone remembering to list it, as long as it is on
// unconditionally or behind an option this fixture turns on; one behind an option
// the fixture does not set needs that option added to it.
func TestEveryMountSourceOfARealBoxedSpawnUnderTheDataRootIsSharedWithTheVM(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the fake in-box identity check runs the host's GNU stat")
	}
	root, err := os.MkdirTemp("/tmp", "w438a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	ws, err := os.MkdirTemp("", "w438ws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(ws) })
	if ws, err = filepath.EvalSymlinks(ws); err != nil {
		t.Fatal(err)
	}

	cli := &spawnClient{running: map[string]bool{}}
	mgr, err := box.New(box.Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: "TEST", IdleTTL: time.Hour, StateRoot: root,
		Client: cli, ExtraCA: testCASetForArgv(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.WaitKeptPasses)
	key := box.BoxKey{Account: "", Profile: "p"}
	name, err := mgr.BoxName(ws, key)
	if err != nil {
		t.Fatal(err)
	}

	// The Library folder, as serve wires it.
	_, _, sessions, err := newLibrary(t.TempDir(), root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	libMount, err := sessions.BoxMount(name)
	if err != nil {
		t.Fatal(err)
	}

	// The bundle: a source with a skill, an imported file and a plugins dir. The
	// import resolver follows CLAUDE.md imports only under the host home, so the
	// source sits in a home of its own: wherever TMPDIR or GOTMPDIR put the temp
	// folders, the import is followed and its mount is in the argv.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(home, ".claude")
	writeArgvFile(t, filepath.Join(src, "CLAUDE.md"), "# rules\n@notes.md\n")
	writeArgvFile(t, filepath.Join(src, "notes.md"), "notes\n")
	writeArgvFile(t, filepath.Join(src, "skills", "demo", "SKILL.md"), "# demo\n")
	for _, d := range []string{"cache/official/demo/1.0.0", "marketplaces/official"} {
		if err := os.MkdirAll(filepath.Join(src, "plugins", d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"installed_plugins.json", "known_marketplaces.json"} {
		writeArgvFile(t, filepath.Join(src, "plugins", f), "{}")
	}
	bm, err := bundle.New(bundle.Options{Source: src, Root: bundleRoot(root), MCPFile: bundle.DefaultMCPFile(src), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	prov := bundle.NewProvider(bm)
	grant, err := prov.For("claude", true)
	if err != nil {
		t.Fatal(err)
	}
	if grant.Imports == 0 {
		t.Fatal("the fixture made no CLAUDE.md import mount, so the test would not cover it")
	}
	// The host's skills and plugin set no longer reach a bundle (Library slice
	// 2): the fixture still has them, and the grant mounts neither.
	for _, m := range grant.Mounts {
		if strings.Contains(m.Box, "/plugins/") || strings.HasSuffix(m.Box, "/.claude/skills") {
			t.Fatalf("the grant mounts %s: %+v", m.Box, grant.Mounts)
		}
	}
	smcp, err := prov.SessionMCPMount("0123456789ab")
	if err != nil {
		t.Fatal(err)
	}

	// The broker's binding folder and this box's own socket folder.
	bdir, err := broker.EnsureBindingDir(root, config.Bindings{GitHub: &config.GitHubBinding{
		Owners: []config.GitHubOwner{{Owner: "culiops", App: "a", Repos: []string{"agent-box"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := broker.Listen("linux", root, 0, proxyline.Key{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ep.Listener.Close() })
	ep.Boxes.Start(func(l net.Listener) { t.Cleanup(func() { l.Close() }) })
	sock, err := ep.Boxes.Acquire(name)
	if err != nil {
		t.Fatal(err)
	}

	// A kept folder the profile holds: the store is read when a box is made.
	conv := mgr.ConversationsKeyFor(ws, key.Account, key.Profile)
	if err := os.MkdirAll(filepath.Join(box.KeptStoreDir(root, conv), "home", ".config", "tool"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeArgvFile(t, filepath.Join(box.KeptStoreDir(root, conv), "home", ".config", "tool", "settings"), "x\n")
	state, err := json.Marshal(box.KeptState{Profile: "p", Workspace: ws, Kept: []box.KeptEntry{{Path: ".config/tool", KeptAt: time.Now(), Status: "kept"}}})
	if err != nil {
		t.Fatal(err)
	}
	writeArgvFile(t, filepath.Join(box.KeptStoreDir(root, conv), "state.json"), string(state))

	extraRO := append([]box.Mount{libMount, smcp, {Host: bdir, Box: broker.BoxDir}, sock}, grant.Mounts...)
	if _, _, _, err := mgr.Wrap(context.Background(), ws, "s1", key, []string{"sh"}, nil, extraRO); err != nil {
		t.Fatal(err)
	}
	if len(cli.runs) != 1 {
		t.Fatalf("docker run was called %d times", len(cli.runs))
	}

	var under, writable []string
	have := map[string]bool{}
	args := cli.runs[0]
	for i, a := range args {
		if a != "--mount" || i+1 >= len(args) {
			continue
		}
		var src string
		readonly := false
		for _, opt := range strings.Split(args[i+1], ",") {
			if v, ok := strings.CutPrefix(opt, "src="); ok {
				src = v
			}
			readonly = readonly || opt == "readonly"
		}
		if vmshares.Within(src, root, false) {
			under = append(under, src)
			if !readonly {
				writable = append(writable, src)
			}
			rel, _ := filepath.Rel(root, src)
			have[strings.Split(rel, string(filepath.Separator))[0]] = true
		}
	}
	// The spawn must really have carried each kind, or the check proves nothing.
	for _, top := range []string{"boxstate", "bundle", "broker", "ca", "library-sessions"} {
		if !have[top] {
			t.Errorf("no --mount source under %s/ in the run: the test did not turn that mount on (sources: %v)", top, under)
		}
	}
	joined := strings.Join(under, "\n")
	for _, part := range []string{"/playwright-mcp", "/.kept/", "/.conversations/", "/session-mcp/", ".imports"} {
		if !strings.Contains(joined, part) {
			t.Errorf("no --mount source holds %q: the test did not turn it on (sources: %v)", part, under)
		}
	}
	mounts := boxvm.DataMounts(root)
	for _, s := range under {
		ok := false
		for _, m := range mounts {
			ok = ok || vmshares.Within(s, m.Location, false)
		}
		if !ok {
			t.Errorf("--mount source %s is inside no DataMounts entry, so on macOS the box VM cannot see it", s)
		}
	}
	// A bind the box may write must lie in a data mount the VM shares writable:
	// a read-only share would turn its writes into errors inside the box.
	for _, s := range writable {
		ok := false
		for _, m := range mounts {
			ok = ok || (m.Writable && vmshares.Within(s, m.Location, false))
		}
		if !ok {
			t.Errorf("writable --mount source %s is not inside a writable DataMounts entry", s)
		}
	}
}
