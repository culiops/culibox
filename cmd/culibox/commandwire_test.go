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
)

type noSecrets struct{}

func (noSecrets) Resolve(string) (string, bool, error) { return "", false, nil }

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
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	body, _ := json.Marshal(broker.CommandRequest{Cwd: filepath.Join(project, "scripts"), Names: []string{"openai"}})
	resp, err := c.Post("http://culibox/v1/command/tokens", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	var got broker.CommandReply
	if err := json.Unmarshal(text, &got); err != nil || resp.StatusCode != http.StatusOK || got.Project != "marketing" ||
		len(got.Tokens) != 1 || got.Tokens[0].Value != "fake-value-1" {
		t.Fatalf("status %d, project %q, %d tokens, %v", resp.StatusCode, got.Project, len(got.Tokens), err)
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
	for _, line := range []string{"startBrokerWithStore(", "lnch.SetProfilesGate(", "pm := web.NewProfileManager(", "SetCommandSource(lnch.CommandProject)", "httpSrv.Serve(ln)"} {
		i := strings.Index(src[at:], line)
		if i < 0 {
			t.Fatalf("main.go: %q is not there, or not after what comes before it", line)
		}
		at += i
	}
}
