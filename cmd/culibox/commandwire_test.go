package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/web"
)

type noSecrets struct{}

func (noSecrets) Resolve(string) (string, bool, error) { return "", false, nil }

// askCommand is one request on the command's socket.
func askCommand(t *testing.T, sock string, req broker.CommandRequest) (int, []byte) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Post("http://culibox/v1/command/tokens", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, text
}

// The service serves the command's socket with the launcher's projects, writes
// the row in the audit store, and Stop closes the socket.
func TestBrokerServiceAnswersACommand(t *testing.T) {
	t.Setenv("CMD_WIRE_FAKE", "fake-value-1")
	dataDir := shortRoot(t)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	svc, err := startBroker(dataDir, dataDir, "linux", 0, func(string) (*session.Session, bool) { return nil, false },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			svc.Stop(context.Background())
		}
	}()
	lnch := launcher.New([]config.AgentConfig{{Name: "marketing", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: project, Tokens: []string{"openai"}}}, noSecrets{}, nil)
	lnch.SetStaticTokens([]config.StaticToken{{Name: "openai", Value: config.KeyRef{Type: "env", Var: "CMD_WIRE_FAKE"}, Env: []string{"OPENAI_API_KEY"}}})
	svc.Hooks.B.SetCommandSource(lnch.CommandProject)

	sock := filepath.Join(dataDir, broker.CommandSockRel)
	status, text := askCommand(t, sock, broker.CommandRequest{Cwd: filepath.Join(project, "scripts"), Names: []string{"openai"}})
	var got broker.CommandReply
	if err := json.Unmarshal(text, &got); err != nil || status != http.StatusOK || got.Project != "marketing" ||
		len(got.Tokens) != 1 || got.Tokens[0].Value != "fake-value-1" {
		t.Fatalf("status %d, project %q, %d tokens, %v", status, got.Project, len(got.Tokens), err)
	}

	svc.Stop(context.Background())
	stopped = true
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("Stop left the command's socket: %v", err)
	}
	a, err := broker.OpenAudit(filepath.Join(dataDir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rows, err := a.ForSession("", 10)
	if err != nil || len(rows) != 1 || rows[0].Outcome != broker.OutcomeFetched || rows[0].Profile != "marketing" ||
		rows[0].Subject != "openai" || rows[0].Tier != broker.TierCommand {
		t.Fatalf("rows %+v %v", rows, err)
	}
}

// With a profiles.json that cannot be read, for whatever reason, the launcher
// holds config.json's projects as they were before the user changed them. A
// command gets none of their tokens: the user may have moved the project to Box
// since, or saved a Box project below it.
func TestCommandGetsNothingWhileTheProjectsCannotBeRead(t *testing.T) {
	const value, inFile = "fake-value-1", "fake-value-in-the-file"
	t.Setenv("CMD_WIRE_FAKE", value)
	const good = `[{"name":"moved","bin":"claude","runtime":"box","default_cwd":"ROOT/moved"},` +
		`{"name":"inner","bin":"claude","runtime":"box","default_cwd":"ROOT/top/inner","env":{"K":"` + inFile + `"}}]`
	const cannot = "PATH cannot be read, so CuliBox cannot tell what your projects allow; fix the file and restart CuliBox"
	for _, tc := range []struct{ what, file, want string }{
		{"a file that reads", good, ""},
		{"a truncated file", good[:len(good)-20], cannot},
		{"a file of a newer CuliBox", `{"version":99,"profiles":` + good + `}`,
			cannot + " (PATH was written by a newer CuliBox (format version 99, this build knows 1); " +
				"run the CuliBox that wrote it, or restore the backup taken before the upgrade (see docs/UPGRADING.md))"},
		// Its parse error quotes what stands there, whatever it is.
		{"a file with a value for its version", `{"version":{"env":{"K":"` + inFile + `"}},"profiles":[]}`, cannot},
	} {
		t.Run(tc.what, func(t *testing.T) {
			dataDir := shortRoot(t)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"top/inner", "moved"} {
				if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			profilesPath := filepath.Join(dataDir, "profiles.json")
			if err := os.WriteFile(profilesPath, []byte(strings.ReplaceAll(tc.file, "ROOT", root)), 0o600); err != nil {
				t.Fatal(err)
			}
			st, parseErr, err := store.OpenOrReadOnly(profilesPath)
			if err != nil || (parseErr == nil) != (tc.want == "") {
				t.Fatalf("parse error %v, error %v", parseErr, err)
			}
			svc, err := startBroker(dataDir, dataDir, "linux", 0, func(string) (*session.Session, bool) { return nil, false },
				func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Stop(context.Background())
			// config.json's: both saved as Host with a token.
			seed := func(name string) config.AgentConfig {
				return config.AgentConfig{Name: name, Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: filepath.Join(root, name), Tokens: []string{"openai"}}
			}
			seeds := []config.AgentConfig{seed("top"), seed("moved")}
			lnch := launcher.New(seeds, noSecrets{}, nil)
			lnch.SetStaticTokens([]config.StaticToken{{Name: "openai", Value: config.KeyRef{Type: "env", Var: "CMD_WIRE_FAKE"}, Env: []string{"OPENAI_API_KEY"}}})
			lnch.SetProfilesGate(launcher.ProfilesNewerGate(parseErr))
			web.NewProfileManager(seeds, nil, "", nil, st, lnch.SetAgents)
			svc.Hooks.B.SetCommandSource(commandSource(lnch, profilesPath, parseErr))

			for _, ask := range []struct {
				broker.CommandRequest
				project string // once the file reads
				given   bool
			}{
				{broker.CommandRequest{Cwd: filepath.Join(root, "top")}, "top", true},
				{broker.CommandRequest{Cwd: filepath.Join(root, "top/inner")}, "inner", false},
				{broker.CommandRequest{Cwd: filepath.Join(root, "moved")}, "moved", false},
				{broker.CommandRequest{Cwd: root, Project: "top"}, "top", true},
				{broker.CommandRequest{Cwd: root, Project: "moved"}, "moved", false},
			} {
				ask.Names = []string{"openai"}
				status, text := askCommand(t, filepath.Join(dataDir, broker.CommandSockRel), ask.CommandRequest)
				where := ask.Project + " in " + ask.Cwd
				if tc.want == "" && ask.given {
					if status != http.StatusOK || !strings.Contains(string(text), value) {
						t.Errorf("%s: status %d, want its token", where, status)
					}
					continue
				}
				want := strings.ReplaceAll(tc.want, "PATH", profilesPath)
				if want == "" {
					want = ask.project + " opens on Box, so its tokens are for its boxes. Set it to Host, or name a Host project with -project."
				}
				var got struct{ Error string }
				if err := json.Unmarshal(text, &got); err != nil || status != http.StatusForbidden || got.Error != want {
					if strings.Contains(string(text), value) || strings.Contains(string(text), inFile) {
						t.Errorf("%s: status %d, and the reply holds a value", where, status)
						continue
					}
					t.Errorf("%s: status %d, %q, want\n%q", where, status, got.Error, want)
				}
			}
		})
	}
}

// What no test runs is serve itself. The source is installed only once the stored
// projects are in the launcher and the gate for a newer profiles.json is set:
// before that it holds config.json's alone, and a command below a stored Box
// project could be given the tokens of a config.json project above it.
func TestServeGivesCommandsTheirProjectsAfterTheyAreLoaded(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src, at := string(b), 0
	for _, line := range []string{"startBrokerWithStore(", "lnch.SetProfilesGate(", "lnch.SetProfilesUnread(profilesPath, parseErr)", "pm := web.NewProfileManager(", "SetCommandSource(commandSource(lnch, profilesPath, parseErr))", "httpSrv.Serve(ln)"} {
		i := strings.Index(src[at:], line)
		if i < 0 {
			t.Fatalf("main.go: %q is not there, or not after what comes before it", line)
		}
		at += i
	}
}
