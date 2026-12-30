package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secrets"
	"github.com/culiops/culibox/internal/session"
)

// awsAckBroker is ackBroker for a project with AWS.
type awsAckBroker struct{ ackBroker }

func (awsAckBroker) ProbeBase(string, string, config.Bindings) map[string]awsprobe.Result { return nil }
func (awsAckBroker) WatchBase(string, []string)                                           {}
func (awsAckBroker) AWSState(string) (time.Time, string, string)                          { return time.Time{}, "", "" }
func (awsAckBroker) AWSConnState(string) map[string]string                                { return nil }
func (awsAckBroker) RevokeGitHub(string)                                                  {}

// On a machine without a box layer no write window can be opened, so neither the
// session list nor the status reply may carry what the page offers one by.
func TestNoWriteWindowsMeansNoWriteRoleToThePage(t *testing.T) {
	resolver, err := secrets.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := config.AWSConnection{Name: "stg", AWSBinding: config.AWSBinding{SourceProfile: "sandbox-admin",
		RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "ap-southeast-1",
		Elevate: &config.AWSElevate{RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent-write"}}}
	legacy := conn.AWSBinding
	legacy.Label = "x"
	l := launcher.New([]config.AgentConfig{
		{Name: "named", Bin: "/bin/sh", Args: []string{"-c", "sleep 30"}, Base: "clean", Runtime: config.RuntimeHost, AWSConnections: []string{"stg"}},
		{Name: "inline", Bin: "/bin/sh", Args: []string{"-c", "sleep 30"}, Base: "clean", Runtime: config.RuntimeHost, AWS: &legacy},
	}, resolver, nil)
	l.SetAWSConnections([]config.AWSConnection{conn})
	mgr := session.NewManager(l, nil, 1<<16, time.Minute)
	mgr.SetBroker(awsAckBroker{ackBroker{dir: t.TempDir()}})
	mgr.SetSpawnAudit(&hostAckRows{}) // a Host start with bindings is recorded or refused

	with, without := ManagerService{M: mgr}, ManagerService{M: mgr, NoWriteWindows: true}
	// offered reports whether in carries a write role the page would offer a window on.
	offered := func(in session.Info) bool {
		if in.AWS != nil && in.AWS.Elevate != nil {
			return true
		}
		for _, c := range in.AWSConnections {
			if c.Elevate != nil || c.WriteCapable {
				return true
			}
		}
		return false
	}
	for _, agent := range []string{"named", "inline"} {
		spawned, err := without.Spawn(launcher.SpawnSpec{Agent: agent, Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mgr.Kill(spawned.ID) })
		if offered(spawned) {
			t.Errorf("%s: the spawn reply offers a window", agent)
		}
		got, ok := without.Get(spawned.ID)
		if !ok || offered(got) || got.AWS == nil && len(got.AWSConnections) != 1 {
			t.Errorf("%s: Get = %+v", agent, got)
		}
		for _, in := range without.List() {
			if offered(in) {
				t.Errorf("%s: the list offers a window: %s", agent, in.ID)
			}
		}
		if full, _ := with.Get(spawned.ID); !offered(full) {
			t.Errorf("%s: with a box layer the write role is gone too", agent)
		}

		status := AWSStatusAdapter{Get: without.Get,
			Stats:  func(string) (broker.Stats, bool) { return broker.Stats{}, false },
			Recent: func(string, int) ([]broker.Row, error) { return nil, nil }}
		a := &API{Sessions: without, AWS: status}
		w := httptest.NewRecorder()
		a.handleSession(w, httptest.NewRequest(http.MethodGet, "/api/sessions/"+spawned.ID+"/aws", nil))
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"elevate"`) {
			t.Errorf("%s: status %d %s", agent, w.Code, w.Body)
		}
	}
}

// Restart and the other replies that carry a session go through the same view.
func TestManagerServiceShowsEverySessionThroughItsView(t *testing.T) {
	b, err := os.ReadFile("adapter.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	src = src[strings.Index(src, "type ManagerService"):strings.Index(src, "// awsRecentRows is")]
	for _, line := range strings.Split(src, "\n") {
		if strings.Contains(line, ".Info()") && !strings.Contains(line, "a.info(") {
			t.Errorf("adapter.go hands out a session as it is: %s", strings.TrimSpace(line))
		}
	}
}
