package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/web"
)

func TestParseArgs(t *testing.T) {
	cases := []struct {
		argv []string
		want cliArgs
	}{
		{nil, cliArgs{Cmd: "serve", ConfigPath: ""}},
		{[]string{"-config", "config.prod.json"}, cliArgs{Cmd: "serve", ConfigPath: "config.prod.json", ConfigSet: true}}, // today's systemd/air form
		{[]string{"serve"}, cliArgs{Cmd: "serve", ConfigPath: ""}},
		{[]string{"serve", "--config", "/x.json"}, cliArgs{Cmd: "serve", ConfigPath: "/x.json", ConfigSet: true}},
		{[]string{"doctor"}, cliArgs{Cmd: "doctor", ConfigPath: ""}},
		{[]string{"bug-report"}, cliArgs{Cmd: "bug-report", ConfigPath: ""}},
		{[]string{"bug-report", "-config", "x.json"}, cliArgs{Cmd: "bug-report", ConfigPath: "x.json", ConfigSet: true}},
		{[]string{"version"}, cliArgs{Cmd: "version"}},
		{[]string{"--version"}, cliArgs{Cmd: "version"}},
	}
	for _, c := range cases {
		got, err := parseArgs(c.argv)
		if err != nil || got != c.want {
			t.Errorf("parseArgs(%q) = %+v,%v want %+v", c.argv, got, err, c.want)
		}
	}
	for _, bad := range [][]string{{"deploy"}, {"serve", "extra"}, {"-nope"}, {"bug-report", "extra"}, {"bug-report", "-rebuild"}, {"version", "extra"}, {"version", "-config", "x"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q): want error", bad)
		}
	}
}

func TestParseArgsInit(t *testing.T) {
	got, err := parseArgs([]string{"init"})
	if err != nil || got != (cliArgs{Cmd: "init"}) {
		t.Errorf("parseArgs(init) = %+v,%v", got, err)
	}
	got, err = parseArgs([]string{"init", "-config", "/c.json"})
	if err != nil || got != (cliArgs{Cmd: "init", ConfigPath: "/c.json", ConfigSet: true}) {
		t.Errorf("parseArgs(init -config) = %+v,%v", got, err)
	}
	for _, bad := range [][]string{{"init", "-rebuild"}, {"init", "-force"}, {"init", "extra"}, {"init", "-base", "x"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q): want error", bad)
		}
	}
}

func TestParseArgsAllowUnverifiedImage(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want cliArgs
	}{
		{[]string{"box", "setup", "-allow-unverified-image"}, cliArgs{Cmd: "box", Sub: "setup", AllowUnverifiedImage: true}},
		{[]string{"init", "-allow-unverified-image"}, cliArgs{Cmd: "init", AllowUnverifiedImage: true}},
		{[]string{"box", "setup"}, cliArgs{Cmd: "box", Sub: "setup"}},
	} {
		got, err := parseArgs(c.argv)
		if err != nil || got != c.want {
			t.Errorf("parseArgs(%q) = %+v,%v want %+v", c.argv, got, err, c.want)
		}
	}
	const want = "-allow-unverified-image only applies to box setup and init"
	for _, bad := range [][]string{
		{"box", "status", "-allow-unverified-image"},
		{"doctor", "-allow-unverified-image"},
		{"serve", "-allow-unverified-image"},
	} {
		_, err := parseArgs(bad)
		if err == nil || err.Error() != want {
			t.Errorf("parseArgs(%q) error = %v, want %q", bad, err, want)
		}
	}
}

func TestUsageListsAllowUnverifiedImage(t *testing.T) {
	for _, line := range []string{
		"culibox init [-check] [-allow-unverified-image] [-config <path>]",
		"[-no-prune|-prune-local] [-allow-unverified-image]",
	} {
		if !strings.Contains(usage, line) {
			t.Errorf("usage does not contain %q", line)
		}
	}
}

// `culibox env`: flags come before the first token, and everything after the
// first "--" is the command's, untouched.
func TestParseArgsEnv(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want cliArgs
		env  envArgs
	}{
		{[]string{"env", "openai", "--", "true"},
			cliArgs{Cmd: "env"}, envArgs{Names: []string{"openai"}, Command: []string{"true"}}},
		{[]string{"env", "-project", "marketing", "-config", "/c.json", "openai", "gh", "--", "./run.sh", "-v"},
			cliArgs{Cmd: "env", ConfigPath: "/c.json", ConfigSet: true},
			envArgs{Project: "marketing", Names: []string{"openai", "gh"}, Command: []string{"./run.sh", "-v"}}},
		{[]string{"env", "--config=/c.json", "--project=marketing", "openai", "--", "true"},
			cliArgs{Cmd: "env", ConfigPath: "/c.json", ConfigSet: true},
			envArgs{Project: "marketing", Names: []string{"openai"}, Command: []string{"true"}}},
		// The command's own "--" and flags named like env's are its own.
		{[]string{"env", "openai", "--", "git", "log", "--", "-project", "-config", "--"},
			cliArgs{Cmd: "env"},
			envArgs{Names: []string{"openai"}, Command: []string{"git", "log", "--", "-project", "-config", "--"}}},
		// Tokens named like the flags, without a dash, are tokens.
		{[]string{"env", "project", "config", "--", "true"},
			cliArgs{Cmd: "env"}, envArgs{Names: []string{"project", "config"}, Command: []string{"true"}}},
	} {
		got, err := parseArgs(c.argv)
		if err != nil || got.Env == nil {
			t.Errorf("parseArgs(%q) = %+v,%v", c.argv, got, err)
			continue
		}
		env := *got.Env
		got.Env = nil
		if got != c.want || !reflect.DeepEqual(env, c.env) {
			t.Errorf("parseArgs(%q) = %+v %+v, want %+v %+v", c.argv, got, env, c.want, c.env)
		}
	}
	for _, bad := range [][]string{
		{"env"},
		{"env", "openai"},
		{"env", "openai", "true"}, // no "--"
		{"env", "--", "true"},     // no token
		{"env", "-project", "marketing", "--", "true"}, // no token
		{"env", "openai", "--"},                        // no command
		{"env", "openai", "--", ""},
		{"env", "openai", "openai", "--", "true"},                // repeated
		{"env", "openai", "-project", "marketing", "--", "true"}, // a flag after the first token
		{"env", "openai", "-config", "--", "true"},               // the same
		{"env", "OPENAI_API_KEY", "--", "true"},                  // a variable's name, not a token's
		{"env", "-rebuild", "openai", "--", "true"},              // another command's flag
		{"env", "-project", "--", "true"},                        // -project without a value
		{"env", "-project", "", "openai", "--", "true"},          // an empty one would mean the folder's
		{"doctor", "-project", "marketing"},                      // -project is env's alone
		{"serve", "-project", "marketing"},
	} {
		if got, err := parseArgs(bad); err == nil {
			t.Errorf("parseArgs(%q) = %+v: want error", bad, got)
		}
	}
}

func TestParseArgsEnvTokenLimit(t *testing.T) {
	argv := []string{"env"}
	for i := range 16 {
		argv = append(argv, "t"+strconv.Itoa(i))
	}
	if got, err := parseArgs(append(argv, "--", "true")); err != nil || len(got.Env.Names) != 16 {
		t.Errorf("16 tokens: %v", err)
	}
	if _, err := parseArgs(append(argv, "t16", "--", "true")); err == nil || err.Error() != "at most 16 tokens at a time" {
		t.Errorf("17 tokens: %v", err)
	}
}

func TestUsageListsEnv(t *testing.T) {
	const line = "  culibox env [-project <name>] [-config <path>] <token> [<token>...] -- <command> [args...]   run a command with a Host project's tokens in its environment\n"
	if !strings.Contains(usage, line) {
		t.Errorf("usage does not contain %q", line)
	}
}

func TestVersionLine(t *testing.T) {
	oldVersion, oldCommit := version, commit
	t.Cleanup(func() { version, commit = oldVersion, oldCommit })
	version, commit = "v1.2.3", "abc123"
	if got, want := versionLine(), "culibox v1.2.3 (abc123)\n"; got != want {
		t.Errorf("versionLine() = %q, want %q", got, want)
	}
	version, commit = "", ""
	if got := versionLine(); !strings.HasPrefix(got, "culibox dev (") {
		t.Errorf("unstamped versionLine() = %q, want prefix %q", got, "culibox dev (")
	}
}

// Closing the terminal tab that runs `agent-box serve` sends SIGHUP. Without it
// here the daemon dies without DetachAll and its attach clients spin at 100% CPU.
func TestShutdownSignalsIncludeHangup(t *testing.T) {
	for _, s := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !containsSig(s) {
			t.Errorf("shutdownSignals missing %v", s)
		}
	}
}

func containsSig(s syscall.Signal) bool {
	for _, x := range shutdownSignals {
		if x == s {
			return true
		}
	}
	return false
}

// A real SIGHUP sent to this process must land on the channel serve listens on.
// Were it missing from shutdownSignals, the default disposition would kill the
// test binary here, which is exactly the daemon's failure mode.
func TestHangupReachesShutdownChannel(t *testing.T) {
	stop := make(chan os.Signal, 1)
	// The not-ignored path (no nohup): the set serve registers then.
	signal.Notify(stop, shutdownSignalsFor(func(os.Signal) bool { return false })...)
	defer signal.Stop(stop)
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case sig := <-stop:
		if sig != syscall.SIGHUP {
			t.Fatalf("got %v, want SIGHUP", sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SIGHUP never reached the shutdown channel")
	}
}

// The handler serve runs on a shutdown signal: attach clients are released
// BEFORE the HTTP server drains, analytics stops, and the log names the signal.
func TestAwaitShutdown_HangupReleasesThenDrains(t *testing.T) {
	var steps []string
	var logged string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGHUP
	awaitShutdown(stop, shutdownSteps{
		DetachAll:     func() int { steps = append(steps, "detach"); return 2 },
		StopAnalytics: func() { steps = append(steps, "analytics") },
		ShutdownHTTP: func(ctx context.Context) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("HTTP shutdown context has no deadline")
			}
			steps = append(steps, "http")
			return nil
		},
	}, func(f string, a ...any) { logged = fmt.Sprintf(f, a...) })
	if got := strings.Join(steps, ","); got != "detach,analytics,http" {
		t.Errorf("steps = %s, want detach,analytics,http", got)
	}
	if !strings.Contains(logged, "received hangup: releasing 2 attach client(s)") {
		t.Errorf("log = %q", logged)
	}
}

// BeginShutdown runs first, before the egress drain: from the signal on, an
// agent exit is the reboot's doing and must not be marked ended.
func TestAwaitShutdown_BeginShutdownBeforeDrainEgress(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		BeginShutdown: func() { steps = append(steps, "begin") },
		DrainEgress:   func(context.Context) { steps = append(steps, "drain") },
		DetachAll:     func() int { steps = append(steps, "detach"); return 0 },
		StopAnalytics: func() {},
		ShutdownHTTP:  func(context.Context) error { return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "begin,drain,detach" {
		t.Errorf("steps = %s, want begin,drain,detach", got)
	}
}

func TestAwaitShutdown_StopsTheBrokerBeforeTheHTTPDrain(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		StopBroker: func(ctx context.Context) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("broker shutdown context has no deadline")
			}
			steps = append(steps, "broker")
		},
		ShutdownHTTP: func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "broker,http" {
		t.Errorf("steps = %s, want broker,http", got)
	}
}

func TestAwaitShutdown_StopsEgressBeforeTheBroker(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		StopEgress: func(ctx context.Context) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("egress shutdown context has no deadline")
			}
			steps = append(steps, "egress")
		},
		StopBroker:   func(context.Context) { steps = append(steps, "broker") },
		ShutdownHTTP: func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "egress,broker,http" {
		t.Errorf("steps = %s, want egress,broker,http", got)
	}
}

func TestAwaitShutdown_StopsRetentionBeforeEgress(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		StopRetention: func() { steps = append(steps, "retention") },
		StopEgress:    func(context.Context) { steps = append(steps, "egress") },
		ShutdownHTTP:  func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "retention,egress,http" {
		t.Errorf("steps = %s, want retention,egress,http", got)
	}
}

// Carry 1: the Host guard refuses everything when AllowedHosts is unset, so the
// serve wiring must fill it from the config.
func TestConfigureServer_HostAllowlistWired(t *testing.T) {
	srv := &web.Server{}
	configureServer(srv, config.Config{BindAddr: "127.0.0.1:8899", EnvLabel: "DEV"})
	if srv.EnvLabel != "DEV" {
		t.Errorf("EnvLabel not wired: %q", srv.EnvLabel)
	}
	h := srv.Handler()
	for host, want := range map[string]int{
		"127.0.0.1:8899":    http.StatusOK,
		"localhost:8899":    http.StatusOK,
		"evil.example:8899": http.StatusForbidden,
	} {
		req := httptest.NewRequest(http.MethodGet, "/login", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("GET /login Host %s = %d, want %d", host, rec.Code, want)
		}
	}
}

// Carry 4: a wildcard bind is not something a browser can open.
func TestLoginURLFor(t *testing.T) {
	const tok = "TOKEN"
	cases := []struct {
		cfg      config.Config
		want     string
		wantHint bool
	}{
		{config.Config{BindAddr: "127.0.0.1:8899"}, "http://127.0.0.1:8899/login#token=TOKEN", false},
		{config.Config{BindAddr: "[::1]:8899"}, "http://[::1]:8899/login#token=TOKEN", false},
		{config.Config{BindAddr: "192.0.2.10:9000"}, "http://192.0.2.10:9000/login#token=TOKEN", false},
		{config.Config{BindAddr: "0.0.0.0:8899", AllowedHosts: []string{"box.example", "mac.lan:8899"}}, "http://mac.lan:8899/login#token=TOKEN", false},
		{config.Config{BindAddr: "0.0.0.0:8899"}, "http://<host>:8899/login#token=TOKEN", true},
		{config.Config{BindAddr: ":8899"}, "http://<host>:8899/login#token=TOKEN", true},
		{config.Config{BindAddr: "[::]:8899"}, "http://<host>:8899/login#token=TOKEN", true},
	}
	for _, c := range cases {
		got, hint := loginURLFor(c.cfg, tok)
		if got != c.want || (hint != "") != c.wantHint {
			t.Errorf("loginURLFor(%q, %v) = %q, hint %q; want %q, hint=%v",
				c.cfg.BindAddr, c.cfg.AllowedHosts, got, hint, c.want, c.wantHint)
		}
	}
}

// Carry 2: a wildcard bind with no allowed_hosts answers every browser with 403.
func TestBindWarning(t *testing.T) {
	for bind, warn := range map[string]bool{
		"127.0.0.1:8899": false, "192.0.2.10:9000": false,
		"0.0.0.0:8899": true, ":8899": true, "[::]:8899": true,
	} {
		got := bindWarning(config.Config{BindAddr: bind})
		if (got != "") != warn {
			t.Errorf("bindWarning(%q) = %q, want warning=%v", bind, got, warn)
		}
	}
	if got := bindWarning(config.Config{BindAddr: "0.0.0.0:8899", AllowedHosts: []string{"mac.lan:8899"}}); got != "" {
		t.Errorf("wildcard with allowed_hosts warned: %q", got)
	}
}

// Carry 2: without an absolute home, the data dir and config search paths
// would silently become relative to wherever serve was started.
func TestServeHome(t *testing.T) {
	for _, c := range []struct {
		home string
		err  error
		ok   bool
	}{
		{"/home/u", nil, true},
		{"", nil, false},
		{"relative/home", nil, false},
		{"", fmt.Errorf("$HOME is not defined"), false},
	} {
		got, err := serveHome(func() (string, error) { return c.home, c.err })
		if (err == nil) != c.ok || (c.ok && got != c.home) {
			t.Errorf("serveHome(%q,%v) = %q,%v want ok=%v", c.home, c.err, got, err, c.ok)
		}
	}
}

// `nohup agent-box serve &` ignores SIGHUP on purpose. signal.Notify would
// re-enable it, so an ignored SIGHUP must stay out of the registered set.
func TestShutdownSignalsFor(t *testing.T) {
	notIgnored := shutdownSignalsFor(func(os.Signal) bool { return false })
	if len(notIgnored) != len(shutdownSignals) {
		t.Errorf("not ignored: got %v, want %v", notIgnored, shutdownSignals)
	}
	hupIgnored := shutdownSignalsFor(func(s os.Signal) bool { return s == syscall.SIGHUP })
	want := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if fmt.Sprint(hupIgnored) != fmt.Sprint(want) {
		t.Errorf("SIGHUP ignored (nohup): got %v, want %v", hupIgnored, want)
	}
	// Only SIGHUP follows the inherited disposition: INT and TERM are how the
	// operator and systemd stop the daemon, and must always take the clean path.
	allIgnored := shutdownSignalsFor(func(os.Signal) bool { return true })
	if fmt.Sprint(allIgnored) != fmt.Sprint(want) {
		t.Errorf("all ignored: got %v, want %v", allIgnored, want)
	}
}

// A signal registered before Reconcile can be handled before Serve starts:
// Shutdown first, then Serve, must still be the clean ErrServerClosed exit.
func TestServeAfterShutdownIsCleanExit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &http.Server{Handler: http.NotFoundHandler()}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("Serve after Shutdown = %v, want ErrServerClosed", err)
	}
}

// profiles.json follows the data dir, so moving data_dir moves the profiles too.
func TestProfilesPathFor(t *testing.T) {
	if got := profilesPathFor(config.Config{}, "/srv/ab"); got != "/srv/ab/profiles.json" {
		t.Errorf("default: got %q", got)
	}
	if got := profilesPathFor(config.Config{ProfilesPath: "/x/p.json"}, "/srv/ab"); got != "/x/p.json" {
		t.Errorf("explicit profiles_path: got %q", got)
	}
}

func TestWarnLeftBehindProfiles(t *testing.T) {
	home := t.TempDir()
	oldRoot := filepath.Join(home, ".local", "share", "agent-box")
	if err := os.MkdirAll(oldRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldRoot, "profiles.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	moved := filepath.Join(t.TempDir(), "profiles.json")
	warnLeftBehindProfiles(config.Config{}, home, moved)
	if !strings.Contains(buf.String(), "profiles used to live there") {
		t.Fatalf("no warning for profiles left in the old root: %q", buf.String())
	}
	buf.Reset()
	warnLeftBehindProfiles(config.Config{}, home, filepath.Join(oldRoot, "profiles.json"))
	warnLeftBehindProfiles(config.Config{ProfilesPath: moved}, home, moved)
	if buf.Len() != 0 {
		t.Fatalf("warned without cause: %q", buf.String())
	}
}

func TestParseBoxSubcommands(t *testing.T) {
	a, err := parseArgs([]string{"box", "setup", "-rebuild"})
	if err != nil || a.Cmd != "box" || a.Sub != "setup" || !a.Rebuild {
		t.Fatalf("got %+v %v", a, err)
	}
	a, err = parseArgs([]string{"box", "stop", "-force"})
	if err != nil || a.Sub != "stop" || !a.Force {
		t.Fatalf("got %+v %v", a, err)
	}
	a, err = parseArgs([]string{"box", "setup", "-recreate", "-force"})
	if err != nil || !a.Recreate || !a.Force {
		t.Fatalf("got %+v %v", a, err)
	}
	for _, bad := range [][]string{{"box"}, {"box", "nuke"}, {"box", "status", "-force"}, {"box", "stop", "-rebuild"},
		{"box", "status", "-ro"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

// The kill-switch must reach the Server (it feeds /api/meta, which the client
// reads to fail closed), and stay off when the config is silent.
func TestConfigureServer_RepliesEnabledWired(t *testing.T) {
	on := &web.Server{}
	configureServer(on, config.Config{BindAddr: "127.0.0.1:8899", RepliesEnabled: true})
	if !on.RepliesEnabled {
		t.Error("RepliesEnabled not wired")
	}
	off := &web.Server{}
	configureServer(off, config.Config{BindAddr: "127.0.0.1:8899"})
	if off.RepliesEnabled {
		t.Error("RepliesEnabled on without config")
	}
}

// The hint under a failed login names the secret this instance really checks.
func TestConfigureServer_OwnPasswordWired(t *testing.T) {
	for env, want := range map[string]bool{"AB_TEST_PASS": true, "": false} {
		srv := &web.Server{}
		configureServer(srv, config.Config{BindAddr: "127.0.0.1:8899", PasswordEnv: env})
		if srv.OwnPassword != want {
			t.Errorf("password_env %q: OwnPassword %v", env, srv.OwnPassword)
		}
	}
}

// The page shows its "open http://127.0.0.1" step only when the listener is on
// loopback (#207), so configureServer must derive that from bind_addr.
func TestConfigureServer_LoopbackBindWired(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"127.0.0.1", config.Config{BindAddr: "127.0.0.1:8899"}, true},
		{"localhost", config.Config{BindAddr: "localhost:8899"}, true},
		{"ipv6 loopback", config.Config{BindAddr: "[::1]:8899"}, true},
		{"tailnet address", config.Config{BindAddr: "100.64.0.1:8899"}, false},
		{"wildcard", config.Config{BindAddr: "0.0.0.0:8899"}, false},
		{"empty", config.Config{BindAddr: ""}, false},
		{"wildcard bind hides the step even when a loopback host is allowed: conservative",
			config.Config{BindAddr: "0.0.0.0:8899", AllowedHosts: []string{"127.0.0.1:8899"}}, false},
	} {
		srv := &web.Server{}
		configureServer(srv, c.cfg)
		if srv.LoopbackBind != c.want {
			t.Errorf("%s: LoopbackBind = %v, want %v", c.name, srv.LoopbackBind, c.want)
		}
	}
}

func TestParseBoxShare(t *testing.T) {
	ok := []struct {
		argv           []string
		action, path   string
		ro, force, cfg bool
	}{
		{[]string{"box", "share", "list"}, "list", "", false, false, false},
		{[]string{"box", "share", "add", "~/x"}, "add", "~/x", false, false, false},
		{[]string{"box", "share", "add", "~/x", "--ro"}, "add", "~/x", true, false, false},
		{[]string{"box", "share", "add", "-ro", "~/x"}, "add", "~/x", true, false, false},
		{[]string{"box", "share", "add", "--ro", "~/x"}, "add", "~/x", true, false, false},
		{[]string{"box", "share", "rm", "~/x"}, "rm", "~/x", false, false, false},
		{[]string{"box", "share", "apply"}, "apply", "", false, false, false},
		{[]string{"box", "share", "apply", "-force"}, "apply", "", false, true, false},
		{[]string{"box", "share", "add", "-config", "c.json", "~/x"}, "add", "~/x", false, false, true},
		{[]string{"box", "share", "add", "~/x", "-config", "c.json"}, "add", "~/x", false, false, true},
	}
	for _, c := range ok {
		a, err := parseArgs(c.argv)
		if err != nil || a.Cmd != "box" || a.Sub != "share" || a.ShareAction != c.action || a.SharePath != c.path || a.ReadOnly != c.ro || a.Force != c.force || a.ConfigSet != c.cfg {
			t.Errorf("%v = %+v, %v", c.argv, a, err)
		}
	}
	bad := map[string][]string{
		"box share needs list, add, rm or apply":  {"box", "share"},
		"box share needs list, add, rm or apply ": {"box", "share", "-force"},
		"unknown box share action":                {"box", "share", "nuke"},
		"needs one <dir>":                         {"box", "share", "add"},
		"needs one <dir> ":                        {"box", "share", "rm", "a", "b"},
		"takes no folder":                         {"box", "share", "list", "x"},
		"-ro only applies":                        {"box", "share", "rm", "x", "-ro"},
		"-force only applies":                     {"box", "share", "list", "-force"},
	}
	for want, argv := range bad {
		if _, err := parseArgs(argv); err == nil || !strings.Contains(err.Error(), strings.TrimSpace(want)) {
			t.Errorf("%v: err = %v, want %q", argv, err, want)
		}
	}
	// box setup takes -force for a folder-list apply.
	if a, err := parseArgs([]string{"box", "setup", "-force"}); err != nil || !a.Force {
		t.Errorf("box setup -force = %+v, %v", a, err)
	}
}

// #362: open egress tunnels drain first, before attach clients are released
// (a browser that re-attached during a drain would not be released again), with
// a context bounded by DrainBound.
func TestAwaitShutdown_DrainsEgressFirst(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DrainBound: time.Minute,
		DrainEgress: func(ctx context.Context) {
			if d, ok := ctx.Deadline(); !ok || time.Until(d) < 50*time.Second {
				t.Errorf("drain context deadline = %v (ok %v), want about a minute", d, ok)
			}
			steps = append(steps, "drain")
		},
		DetachAll:     func() int { steps = append(steps, "detach"); return 0 },
		StopAnalytics: func() {},
		StopEgress:    func(context.Context) { steps = append(steps, "egress") },
		ShutdownHTTP:  func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "drain,detach,egress,http" {
		t.Errorf("steps = %s, want drain,detach,egress,http", got)
	}
}

// A second signal during the drain cuts it at once.
func TestAwaitShutdown_SecondSignalCutsTheDrain(t *testing.T) {
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	cut := make(chan time.Duration, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		awaitShutdown(stop, shutdownSteps{
			DrainBound: time.Minute,
			DrainEgress: func(ctx context.Context) {
				start := time.Now()
				stop <- syscall.SIGINT
				<-ctx.Done()
				cut <- time.Since(start)
			},
			DetachAll:     func() int { return 0 },
			StopAnalytics: func() {},
			ShutdownHTTP:  func(context.Context) error { return nil },
		}, func(string, ...any) {})
	}()
	select {
	case d := <-cut:
		if d > 5*time.Second {
			t.Fatalf("the second signal took %s to cut the drain", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a second signal did not cut the drain")
	}
	<-done
}

// The drain bound stays under what each service manager allows a stop: 90 s
// in the systemd unit, about 20 s for an installed LaunchAgent with no ExitTimeOut.
func TestEgressDrainBound(t *testing.T) {
	if got := egressDrainBound("linux"); got != time.Minute {
		t.Errorf("linux = %s, want 1m", got)
	}
	// Under launchd's 20 s default with room for StopRetention, StopImageCheck
	// (2 s each) and the 3 s stop context.
	if got := egressDrainBound("darwin"); got+7*time.Second >= 20*time.Second {
		t.Errorf("darwin = %s, want room under launchd's 20 s default", got)
	}
}
