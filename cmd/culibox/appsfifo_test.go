package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/config"
)

// E5 fix round 1, Important 2: a FIFO as the AWS config file never holds up
// the apps engine. The gate's account read for an sso_direct connection
// answers at once (the account is unread), so Run now is refused with words
// that send the person to the AWS config, a tick looks at the instance, and
// the engine halts within its bound. Before, the read blocked in open(2)
// under the scheduler's lock and Halt waited for it for good.
func TestAppsEngineWithAFIFOAWSConfig(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "config")
	if err := os.WriteFile(regular, []byte("[profile sso-p]\nsso_account_id = 210987654321\nsso_role_name = ReadOnly\nsso_start_url = https://example.awsapps.com/start\nsso_region = us-east-1\nregion = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	t.Cleanup(func() { // release readers a regression left blocked
		for i := 0; i < 16; i++ {
			if f, err := os.OpenFile(pipe, os.O_RDWR, 0); err == nil {
				f.Close()
			}
		}
	})
	t.Setenv("AWS_CONFIG_FILE", regular)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "none"))
	d, pj, _ := appsTestDeps(t)
	pj.conns = []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "sso-p", Region: "us-east-1",
		Mode: config.AWSModeSSODirect, EgressAllow: []string{"ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"}}}}
	eng := startApps(d)
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			eng.Begin()
			eng.Wait(5 * time.Second)
		}
	})
	in := approveFixture(t, eng.Store, enableFixture(t, eng.Svc))

	t.Setenv("AWS_CONFIG_FILE", pipe)
	ran := make(chan error, 1)
	go func() { ran <- eng.Sched.RunNow(in.ID, "web") }()
	select {
	case err := <-ran:
		var ref *schedule.Refused
		if !errors.As(err, &ref) || ref.Reason != "Can't read the AWS account for main; check the AWS config" {
			t.Fatalf("Run now: %v; want refused with the AWS config words", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run now is blocked on the FIFO config")
	}
	halted := make(chan struct{})
	go func() {
		eng.Begin()
		eng.Wait(5 * time.Second)
		close(halted)
	}()
	select {
	case <-halted:
		stopped = true
	case <-time.After(8 * time.Second):
		t.Fatal("the engine did not halt: a read of the FIFO config holds it")
	}
}
