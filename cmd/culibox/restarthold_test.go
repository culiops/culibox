package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/session"
)

// #495: a restart of CuliBox holds the folders of what ran before it only when the
// audit log says that write credentials may be left, or cannot say.
func TestStartAsksTheRecordBeforeItHolds(t *testing.T) {
	dataDir := shortRoot(t)
	before := lookAWS
	lookAWS = func() (string, error) { return "", os.ErrNotExist }
	defer func() { lookAWS = before }()
	start := func() *brokerService {
		t.Helper()
		svc, err := startBroker(dataDir, dataDir, "linux", 0, func(string) (*session.Session, bool) { return nil, false },
			func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	run := func(what string, held bool, during func(a *broker.Audit)) {
		t.Helper()
		svc := start()
		for _, sid := range []string{"old-1", ""} {
			if why, _ := svc.Hooks.B.WriteHold(sid, time.Now()); (why != "") != held {
				t.Errorf("%s: session %q: %q", what, sid, why)
			}
		}
		svc.Stop(context.Background())
		if during == nil {
			return
		}
		a, err := broker.OpenAudit(filepath.Join(dataDir, "audit.db"))
		if err != nil {
			t.Fatal(err)
		}
		during(a)
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
	forget := func(a *broker.Audit) { // the hold of this start is over
		if clear, why := a.RestartClear(time.Now().Add(time.Hour)); !clear {
			t.Fatalf("an hour later: %s", why)
		}
	}
	run("the first start ever", true, forget)
	run("nothing was granted", false, nil)
	run("nor the time after", false, func(a *broker.Audit) {
		now := time.Now()
		if err := a.RecordApproval(broker.ApprovalRow{Time: now, SessionID: "old-1", Action: broker.ActionGranted, Until: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	})
	run("a window was open", true, nil)
	run("a second restart soon after", true, nil) // the window is closed in the record by now
	if err := os.Remove(filepath.Join(dataDir, "audit.mark")); err != nil {
		t.Fatal(err)
	}
	run("no mark", true, nil)
}
