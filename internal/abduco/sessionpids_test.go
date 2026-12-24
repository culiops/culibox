package abduco

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// listedSession makes id show up in List(): a unix socket named like abduco's.
func listedSession(t *testing.T, a *Adapter, id string) {
	t.Helper()
	d := filepath.Join(a.SocketDir, "abduco", "u")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(d, id+"@h"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

func writePidfile(t *testing.T, a *Adapter, id string, inner, srv int) {
	t.Helper()
	if err := os.MkdirAll(a.PidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b := []byte(fmt.Sprintf("inner=%d srv=%d", inner, srv))
	if err := os.WriteFile(a.pidfile(id), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startFakeServer runs `<dir>/abduco-fake <id>`: its argv holds an abduco-named
// token and the id, which is exactly what srvIsOurs asks for.
func startFakeServer(t *testing.T, dir, id string) int {
	t.Helper()
	script := filepath.Join(dir, "abduco-fake")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, id)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	// The shell must have exec'd its script argv before the guard reads it.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a := &Adapter{procs: only(t, cmd.Process.Pid)}
		if a.srvIsOurs(cmd.Process.Pid, id) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cmd.Process.Pid
}

// Review Focus 3: a pid that is not our abduco server for the id (reused by
// something else) must never be attributed to CuliBox.
func TestSessionPidsGuardsReusedPid(t *testing.T) {
	dir := shortTempDir(t)
	a := &Adapter{SocketDir: dir, PidDir: filepath.Join(dir, "pids"), procs: only(t)}

	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _, _ = sleeper.Process.Wait() }()

	listedSession(t, a, "reused-1")
	writePidfile(t, a, "reused-1", 12345, sleeper.Process.Pid)

	listedSession(t, a, "real-1")
	writePidfile(t, a, "real-1", 12345, startFakeServer(t, dir, "real-1"))

	listedSession(t, a, "init-1") // srv <= 1 is never trusted
	writePidfile(t, a, "init-1", 12345, 1)

	got := a.SessionPids()
	if _, ok := got["reused-1"]; ok {
		t.Fatalf("a reused pid was attributed to a session: %v", got)
	}
	if _, ok := got["init-1"]; ok {
		t.Fatalf("pid 1 was attributed to a session: %v", got)
	}
	if want := a.pidfileSrv(t, "real-1"); got["real-1"] != want || want <= 1 {
		t.Fatalf("real server missing: got %v, want real-1=%d", got, want)
	}
	if len(got) != 1 {
		t.Fatalf("want exactly one entry, got %v", got)
	}
}

func (a *Adapter) pidfileSrv(t *testing.T, id string) int {
	t.Helper()
	_, srv, err := readPidfile(a.pidfile(id))
	if err != nil {
		t.Fatal(err)
	}
	return srv
}
