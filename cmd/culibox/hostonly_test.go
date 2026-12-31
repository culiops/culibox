package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxaddr"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/proxyline"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/unattended"
	"github.com/culiops/culibox/internal/web"
)

// A machine without a box layer (no Docker): the broker serves Host sessions and
// `culibox env`, nothing opens for boxes, and no write window is offered.

func noLayerBroker(t *testing.T, goos string, sessions map[string]*session.Session, entries []config.StaticToken) (*brokerService, string) {
	t.Helper()
	dataDir := shortRoot(t)
	svc, err := startBrokerWithStore(dataDir, dataDir, goos, 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, entries, nil, nil, proxyline.Key{}, true)
	if err != nil {
		t.Fatal(err)
	}
	return svc, dataDir
}

// The broker's place with a layer is the layer's; without one it is the data dir
// as `culibox env` computes it, so that the command finds the socket.
func TestBrokerPlace(t *testing.T) {
	data := filepath.Join(shortRoot(t), "data")
	if err := os.Symlink(shortRoot(t), data); err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", "darwin"} {
		root, addrs, key, hostOnly := brokerPlace(nil, data, goos)
		if root != stateRootFor(data, goos) || addrs != nil || !key.IsZero() || !hostOnly {
			t.Errorf("%s without a layer: %q, %v, hostOnly %v", goos, root, addrs, hostOnly)
		}
	}
	layer := &boxLayer{stateRoot: "/the/state", relayKey: testRelayKey,
		addrs: boxaddr.New(context.Background(), nil, time.Now)}
	root, addrs, key, hostOnly := brokerPlace(layer, data, "darwin")
	if root != "/the/state" || addrs != layer.addrs || key != testRelayKey || hostOnly {
		t.Errorf("with a layer: %q, %v, hostOnly %v", root, addrs, hostOnly)
	}
}

func TestStartBrokerHostOnlyServesAHostSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	t.Setenv("HOST_ONLY_FAKE", "fake-value-1")
	entry := config.StaticToken{Name: "openai", Value: config.KeyRef{Type: "env", Var: "HOST_ONLY_FAKE"}, Env: []string{"OPENAI_API_KEY"}}
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			sessions := map[string]*session.Session{"claude-1": {ID: "claude-1", Agent: "claude", Runtime: config.RuntimeHost,
				HostBroker: true, BrokerNonce: wireNonce, Tokens: []config.StaticToken{entry}}}
			svc, dataDir := noLayerBroker(t, goos, sessions, []config.StaticToken{entry})
			stopped := false
			defer func() {
				if !stopped {
					svc.Stop(context.Background())
				}
			}()
			if ep := svc.Hooks.EP; ep.Listener != nil || ep.Boxes != nil || ep.BoxURL != "" {
				t.Fatalf("something for boxes opened: %v %v %q", ep.Listener, ep.Boxes, ep.BoxURL)
			}
			if got, want := brokerListening(svc.Hooks), "credential broker listening for Host sessions only (no box layer)"; got != want {
				t.Errorf("log line = %q, want %q", got, want)
			}

			_, dir, err := svc.Hooks.HostFor("claude-1", config.Bindings{Tokens: []config.StaticToken{entry}}, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			own := filepath.Join(dir, "s")
			if code, body := postStaticToken(t, own, svc.Hooks.Token("claude-1", wireNonce), "openai"); code != http.StatusOK || !strings.Contains(body, "fake-value-1") {
				t.Fatalf("the session's token over its own socket: %d", code)
			}

			cmd := filepath.Join(dataDir, broker.CommandSockRel)
			ask := broker.CommandRequest{Cwd: dataDir, Names: []string{"openai"}}
			if code, _ := askCommand(t, cmd, ask); code != http.StatusServiceUnavailable {
				t.Fatalf("a command before the projects are loaded: %d, want 503", code)
			}
			svc.Hooks.B.SetCommandSource(func(string, string) (string, []config.StaticToken, error) {
				return "marketing", []config.StaticToken{entry}, nil
			})
			if code, _ := askCommand(t, cmd, ask); code != http.StatusOK {
				t.Fatalf("a command: %d", code)
			}

			done := make(chan struct{})
			go func() { svc.Stop(context.Background()); close(done) }()
			select {
			case <-done:
				stopped = true
			case <-time.After(10 * time.Second):
				t.Fatal("Stop did not return")
			}
			for _, sock := range []string{own, cmd} {
				if _, err := os.Lstat(sock); !os.IsNotExist(err) {
					t.Errorf("Stop left %s: %v", sock, err)
				}
			}
		})
	}
}

// With a box layer the broker's line and its listeners are as they were.
func TestStartBrokerWithALayerStillOpensForBoxes(t *testing.T) {
	svc, _ := boxWireBroker(t)
	if ep := svc.Hooks.EP; ep.Listener == nil || ep.Boxes == nil || ep.Hosts == nil || ep.Command == nil {
		t.Fatalf("endpoint %+v", svc.Hooks.EP)
	}
	if got, want := brokerListening(svc.Hooks), "credential broker listening on "+svc.Hooks.EP.BoxURL; got != want {
		t.Errorf("log line = %q, want %q", got, want)
	}
}

func hostElevatable() map[string]*session.Session {
	s := boundSess("aws-1")
	s.Runtime, s.Box, s.Exclusive = config.RuntimeHost, "", false
	s.HostBroker, s.BrokerNonce = true, wireNonce
	return map[string]*session.Session{"aws-1": s}
}

// Without a box layer no write window opens (a window needs the boxes to hold
// the folder), and the page's AWS sign-in still works for a Host session.
func TestWireElevationWithoutBoxes(t *testing.T) {
	before := lookAWS
	lookAWS = func() (string, error) { return "", errors.New("none") }
	defer func() { lookAWS = before }()
	sessions := hostElevatable()
	svc, _ := noLayerBroker(t, "linux", sessions, nil)
	defer svc.Stop(context.Background())
	api, status := &web.API{}, svc.Status
	var step string
	wireElevation(api, &status, svc, nil, func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func() []session.Info { return []session.Info{{ID: "aws-1"}} },
		func() (string, string) { return step, "" })

	if status.Elevation != nil || status.Grant != nil {
		t.Error("the status reply speaks of a write window")
	}
	if api.Elevation == nil || status.SSO == nil || status.SignIn == nil {
		t.Fatal("the sign-in is not wired")
	}
	_, err := api.Elevation.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply", Cred: broker.CredCookie})
	if !errors.Is(err, broker.ErrElevateRefused) || !strings.Contains(err.Error(), "write windows need boxes") {
		t.Fatalf("Grant = %v, want a refusal that says why", err)
	}
	if v, ok := svc.Hooks.B.Elevation("aws-1"); ok {
		t.Fatalf("a window opened: %+v", v)
	}
	if rows, err := svc.Status.Approvals("aws-1", 0, 10); err != nil || len(rows) != 1 || rows[0].Action != broker.ActionRefused {
		t.Errorf("approval rows %+v %v, want the refusal", rows, err)
	}
	// What to do is read at the time of the refusal: a Docker installed since
	// boot asks for a restart, as the refusal of a Box session does.
	step = "Docker was installed after CuliBox started. Restart it."
	_, err = api.Elevation.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "apply", Cred: broker.CredCookie})
	if !errors.Is(err, broker.ErrElevateRefused) || !strings.HasSuffix(err.Error(), "write windows need boxes: "+step) {
		t.Errorf("Grant = %v, want the next step of the moment", err)
	}
	if _, err := api.Elevation.Grant("nope-1", broker.ElevateRequest{Minutes: 30, Cred: broker.CredCookie}); !errors.Is(err, web.ErrElevationUnknown) {
		t.Errorf("an unknown session: %v", err)
	}
	// No aws CLI here: the sign-in answers with the command to run, not with
	// "no such session".
	var noCLI *web.SSOLoginError
	if _, err := api.Elevation.SSOLogin("aws-1", ""); !errors.As(err, &noCLI) || noCLI.Command == "" {
		t.Errorf("SSOLogin = %v, want the host command", err)
	}
}

// With a box layer the service is the one it was, with every check.
func TestWireElevationWithBoxes(t *testing.T) {
	sessions := hostElevatable()
	svc, _ := boxWireBroker(t)
	api, status := &web.API{}, svc.Status
	wireElevation(api, &status, svc, &box.Manager{}, func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func() []session.Info { return nil }, nil)
	es, ok := api.Elevation.(elevationService)
	if !ok || es.blocker == nil || es.claim == nil || es.hosts == nil {
		t.Fatalf("api.Elevation = %T %+v", api.Elevation, api.Elevation)
	}
	if status.Elevation == nil || status.Grant == nil || status.SSO == nil || status.SignIn == nil {
		t.Error("the status reply lost a part")
	}
}

// A machine without a box layer started before the broker ran there, so a file
// the broker cannot use does not stop serve now. A machine with boxes keeps the
// exit: its boxes depend on the broker.
func TestBrokerThatCannotUseItsFiles(t *testing.T) {
	for _, c := range []struct {
		name, file string
		damage     func(path string) error
	}{
		{"audit.db is not a database", "audit.db", func(p string) error { return os.WriteFile(p, []byte(strings.Repeat("garbage ", 512)), 0o600) }},
		{"broker.secret has the wrong length", "broker.secret", func(p string) error { return os.WriteFile(p, []byte("short"), 0o600) }},
		{"broker.secret cannot be read", "broker.secret", func(p string) error { return os.Mkdir(p, 0o700) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dataDir := shortRoot(t)
			path := filepath.Join(dataDir, c.file)
			if err := c.damage(path); err != nil {
				t.Fatal(err)
			}
			_, err := startBrokerWithStore(dataDir, dataDir, "linux", 0,
				func(string) (*session.Session, bool) { return nil, false },
				func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil, nil, nil, proxyline.Key{}, true)
			if err == nil {
				t.Fatal("the broker started")
			}
			line, fatal := brokerFailed(err, true)
			if fatal {
				t.Errorf("serve would stop on a machine without boxes: %q", line)
			}
			for _, want := range []string{path, "credentials will not start", "`culibox env` gets no answer", "restarted"} {
				if !strings.Contains(line, want) {
					t.Errorf("log line %q lacks %q", line, want)
				}
			}
			if line, fatal := brokerFailed(err, false); !fatal || line != err.Error() {
				t.Errorf("with a box layer: %q, fatal %v; want the error, fatal", line, fatal)
			}
		})
	}
	listen := fmt.Errorf("%w: %v", errBrokerListen, "address in use")
	for _, hostOnly := range []bool{true, false} {
		line, fatal := brokerFailed(listen, hostOnly)
		if fatal || line != listen.Error()+". CuliBox starts without it: a session with credentials will not start and `culibox env` gets no answer until this is fixed and CuliBox is restarted" {
			t.Errorf("a listen failure, hostOnly %v: %q, fatal %v", hostOnly, line, fatal)
		}
	}
}

// Apps run in boxes. Without a box layer the AWS check and the turning on of
// apps without a sign-in say so, with what to do about it.
func TestUnattendedWithoutBoxesRefusesTheCheck(t *testing.T) {
	step := "Docker was not found when CuliBox started."
	for name, c := range map[string]struct {
		next func() (string, string)
		want string
	}{
		"a next step":  {func() (string, string) { return step, "" }, step},
		"nothing said": {nil, "CuliBox could not set up boxes when it started. Run `culibox doctor` to see why."},
	} {
		dir := t.TempDir()
		w := startUnattended(unattendedDeps{cfg: config.Config{AppsUnattended: true}, dataDir: dir,
			conns: func() []config.AWSConnection { return nil }, audit: &lazyAudit{path: filepath.Join(dir, "audit.db")},
			noLayer: true, next: c.next})
		_, checkErr := w.Setup.Check(context.Background(), "sandbox", "")
		for what, err := range map[string]error{"check": checkErr, "on": w.Setup.TurnOn(context.Background(), "sandbox", "x", nil, "web")} {
			if !errors.Is(err, unattended.ErrNoBoxes) || err.Error() != unattended.ErrNoBoxes.Error()+": "+c.want {
				t.Errorf("%s, %s: %v", name, what, err)
			}
		}
	}
	dir := t.TempDir()
	w := startUnattended(unattendedDeps{cfg: config.Config{AppsUnattended: true}, dataDir: dir,
		conns: func() []config.AWSConnection { return nil }, audit: &lazyAudit{path: filepath.Join(dir, "audit.db")}})
	if _, err := w.Setup.Check(context.Background(), "sandbox", ""); !errors.Is(err, unattended.ErrNoConnection) {
		t.Errorf("with boxes: %v", err)
	}
}

// What no test runs is serve itself: the broker starts whether or not there is a
// box layer, and without one the sessions are listed with no write role.
func TestServeStartsTheBrokerWithoutABoxLayerToo(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src, at := string(b), 0
	for _, line := range []string{"var brokerSvc *brokerService", "web.ManagerService{M: mgr, NoWriteWindows: boxes == nil}",
		"brokerPlace(layer, dataDir, runtime.GOOS)", "startBrokerWithStore(", "brokerFailed(err, hostOnly)", "brokerListening(brokerUp.Hooks)", "noLayer: layer == nil, next: nextStepFunc(boxNext)",
		"&web.API{Sessions: sessionsView, Past: sessionsView,", "wireElevation(api, &status, brokerSvc, boxes, mgr.Get, mgr.List, nextStepFunc(boxNext))"} {
		i := strings.Index(src[at:], line)
		if i < 0 {
			t.Fatalf("main.go: %q is not there, or not after what comes before it", line)
		}
		at += i
	}
	start := src[strings.Index(src, "var brokerSvc *brokerService"):strings.Index(src, "startBrokerWithStore(")]
	if strings.Contains(start, "if layer != nil") {
		t.Error("main.go starts the broker only with a box layer")
	}
}

// The hold that a restart puts on folders is the box layer's. A machine without
// one has no box to hold a folder from, so the log does not speak of it.
func TestHostOnlyBrokerLogsNoFolderHold(t *testing.T) {
	var svc *brokerService
	got := captureLog(t, func() { svc, _ = noLayerBroker(t, "linux", nil, nil) })
	defer svc.Stop(context.Background())
	if strings.Contains(got, "folders of boxes") {
		t.Errorf("log = %q", got)
	}
}
