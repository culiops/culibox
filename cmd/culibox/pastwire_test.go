package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/pastsessions"
)

// What was recorded in the last seconds is on disk when serve is told to stop,
// before the HTTP server drains: the process can be gone after that.
func TestShutdownWritesPastSessions(t *testing.T) {
	dir := t.TempDir()
	st := openPastSessions(dir)
	stopPast := runPastSessions(st)
	e := pastsessions.Entry{Place: pastsessions.HostPlace(""), AgentSessionID: "aaaa-1", Project: "p", Cwd: "/home/user/p", Runtime: config.RuntimeHost, Started: time.Now()}
	if !st.Put(e) {
		t.Fatal("not recorded")
	}
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	drained := false
	awaitShutdown(stop, shutdownSteps{
		DetachAll:        func() int { return 0 },
		StopAnalytics:    func() {},
		StopPastSessions: stopPast,
		ShutdownHTTP: func(context.Context) error {
			drained = true
			if _, ok := openPastSessions(dir).Get(e.Place, e.AgentSessionID); !ok {
				t.Error("the entry is not on disk")
			}
			return nil
		},
	}, func(string, ...any) {})
	if !drained {
		t.Fatal("no HTTP drain")
	}
}

func TestUnreadablePastSessionsIsLoggedOnce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, pastSessionsName), []byte(`{"version": 99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	openPastSessions(dir)
	if out := buf.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, pastsessions.ErrNewerVersion.Error()) {
		t.Fatalf("log %q", out)
	}
}

func TestPastKnownAsksEachTime(t *testing.T) {
	roots := []string{"/r"}
	known := pastKnown(func() []config.AgentConfig { return []config.AgentConfig{{Name: "p"}} },
		func() []string { return slices.Clone(roots) }, func() []string { return []string{"/boxed"} },
		func() []account.Resolved {
			return []account.Resolved{account.DefaultResolved(""), {Account: account.Account{Name: "work"}}}
		})
	known()
	roots = append(roots, "/r2")
	projects, folders, accounts := known()
	if len(projects) != 1 || !slices.Equal(folders, []string{"/r", "/r2", "/boxed"}) || !slices.Equal(accounts, []string{account.Default, "work"}) {
		t.Fatalf("%v %v %v", projects, folders, accounts)
	}
}
