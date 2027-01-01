package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"
)

// fakeOldNet is the egress service and docker as the old network's keeper sees
// them.
type fakeOldNet struct {
	names           string // what docker ps prints
	psErr           error
	readyErr, rmErr error
	readies, closes int
	ps              [][]string
}

func (f *fakeOldNet) Network() string { return "agentbox-egress-X" }
func (f *fakeOldNet) ReadyOldNetwork(context.Context) error {
	f.readies++
	return f.readyErr
}
func (f *fakeOldNet) CloseOldNetwork(context.Context) error {
	f.closes++
	return f.rmErr
}
func (f *fakeOldNet) Run(_ context.Context, args []string) (string, error) {
	f.ps = append(f.ps, args)
	return f.names, f.psErr
}

// logTo sends the log to a buffer for the test's length.
func logTo(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// A docker that does not answer says nothing about the boxes: nothing is closed
// under them, and the next pass asks again.
func TestOldNetworkAsksAgainWhenDockerIsSilent(t *testing.T) {
	logTo(t)
	f := &fakeOldNet{psErr: errors.New("Cannot connect to the Docker daemon")}
	o := &oldNetwork{svc: f, docker: f}
	if o.pass(context.Background()) || f.closes != 0 || f.readies != 0 {
		t.Fatalf("settled, or acted on no answer: %+v", f)
	}
	f.psErr, f.names = nil, "ab-box-0123456789ab\n"
	if o.pass(context.Background()) || f.readies != 1 {
		t.Fatalf("%+v: a box on the old network needs its listener", f)
	}
	want := []string{"ps", "--filter", "network=agentbox-egress-X", "--format", "{{.Names}}"}
	if strings.Join(f.ps[0], " ") != strings.Join(want, " ") {
		t.Fatalf("argv %q", f.ps[0])
	}
}

func TestOldNetworkGoesWithTheLastBox(t *testing.T) {
	buf := logTo(t)
	f := &fakeOldNet{names: "ab-box-0123456789ab\n"}
	o := &oldNetwork{svc: f, docker: f, hostPorts: func() string { return "TCP ports 22 listen on all addresses" }}
	for range 3 {
		if o.pass(context.Background()) {
			t.Fatal("settled while a box needs it")
		}
	}
	if f.closes != 0 || f.readies != 3 {
		t.Fatalf("%+v", f)
	}
	if got := buf.String(); strings.Count(got, "TCP ports 22") != 1 || strings.Count(got, "ab-box-0123456789ab") != 1 {
		t.Fatalf("said not exactly once: %s", got)
	}
	f.names, f.rmErr = "", errors.New("network has active endpoints")
	if o.pass(context.Background()) || f.closes != 1 {
		t.Fatal("settled although docker kept the network")
	}
	f.rmErr = nil
	if !o.pass(context.Background()) {
		t.Fatal("not settled with no box and no network")
	}
}

// Without an old box nothing is said about host ports: a new box reaches none.
func TestNoOldBoxNoWarning(t *testing.T) {
	buf := logTo(t)
	f := &fakeOldNet{}
	o := &oldNetwork{svc: f, docker: f, hostPorts: func() string { return "TCP ports 22 listen on all addresses" }}
	if !o.pass(context.Background()) || buf.Len() != 0 || f.readies != 0 {
		t.Fatalf("log %q, %+v", buf.String(), f)
	}
}

func TestOldNetworkWatchStopsWhenSettled(t *testing.T) {
	logTo(t)
	f := &fakeOldNet{names: "ab-box-0123456789ab\n"}
	o := &oldNetwork{svc: f, docker: f}
	stop := o.watch(time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	stop()
	if f.readies < 2 {
		t.Fatalf("%d passes", f.readies)
	}
	f.names = ""
	stop = o.watch(time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	stop()
	if f.closes != 1 {
		t.Fatalf("%d closes, want the watch to end after the first", f.closes)
	}
}

func TestNewBoxesAreNotWarnedAbout(t *testing.T) {
	buf := logTo(t)
	f := &fakeOldNet{names: "ab-box-1\tnone\nab-box-2\tagentbox-egress-X\n"}
	warnBridgeBoxes(context.Background(), f, "X", "none")
	if got := buf.String(); strings.Contains(got, "ab-box-1") || !strings.Contains(got, "ab-box-2") || !strings.Contains(got, "earlier CuliBox") {
		t.Fatalf("log: %s", got)
	}
	buf.Reset()
	f.names = "ab-box-1\tnone\n"
	if warnBridgeBoxes(context.Background(), f, "X", "none"); buf.Len() != 0 {
		t.Fatalf("log: %s", buf)
	}
}

// At boot: a box of an earlier CuliBox that outlived the update keeps its
// listener; the keeper runs until it is gone.
func TestLinuxBootLooksForOldBoxes(t *testing.T) {
	_, _, dir := socketLayer(t)
	b, _ := os.ReadFile(dir + "/log")
	if !strings.Contains(string(b), "ps --filter network=") {
		t.Fatalf("docker was never asked: %s", b)
	}
}
