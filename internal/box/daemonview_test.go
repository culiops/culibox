package box

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #119: DaemonView says which daemon a spawn would talk to without starting a
// container: docker's own words for it (OperatingSystem, Name) and the endpoint
// the CLI resolved. The endpoint is always what `docker context inspect` (no
// name: the CURRENT context) prints, never read from the env here: docker
// resolves DOCKER_HOST, DOCKER_CONTEXT and its config with its own precedence
// and normalises a DOCKER_HOST with no scheme to tcp://, so only its answer is
// the endpoint a `docker run` would use. EnvSet only says whether either
// variable is set in this process.
func TestDaemonViewReadsTheDaemonAndItsEndpoint(t *testing.T) {
	const desktop = "Docker Desktop\ndocker-desktop"
	for _, tc := range []struct {
		name         string
		host, dctx   string
		ctxOut       string
		ctxCode      int
		wantEndpoint string
		wantEnvSet   bool
	}{
		{name: "current context", ctxOut: "unix:///run/user/1000/docker.sock", wantEndpoint: "unix:///run/user/1000/docker.sock"},
		{name: "DOCKER_HOST set: docker's parsed host is the endpoint, not the raw value", host: "203.0.113.5:2376", ctxOut: "tcp://203.0.113.5:2376", wantEndpoint: "tcp://203.0.113.5:2376", wantEnvSet: true},
		{name: "DOCKER_CONTEXT set: whatever docker resolved", host: "tcp://198.51.100.1:2376", dctx: "remote", ctxOut: "ssh://dev@host.example", wantEndpoint: "ssh://dev@host.example", wantEnvSet: true},
		{name: "context that cannot be read leaves the endpoint unknown", ctxCode: 1, wantEndpoint: ""},
	} {
		t.Setenv("DOCKER_HOST", tc.host)
		t.Setenv("DOCKER_CONTEXT", tc.dctx)
		stderrs := map[string]string{}
		if tc.ctxCode != 0 {
			stderrs["context"] = "context not found"
		}
		bin, log := fakeDockerStderr(t, map[string]string{"info": desktop, "context": tc.ctxOut}, stderrs, map[string]int{"context": tc.ctxCode})
		v, err := CLIClient{Bin: bin}.DaemonView(context.Background())
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if v.OperatingSystem != "Docker Desktop" || v.Name != "docker-desktop" || v.Endpoint != tc.wantEndpoint || v.EnvSet != tc.wantEnvSet {
			t.Errorf("%s: view = %+v, want Docker Desktop / docker-desktop / %q / EnvSet %v", tc.name, v, tc.wantEndpoint, tc.wantEnvSet)
		}
		// Asked in every env: the env is never trusted over docker.
		b, _ := os.ReadFile(log)
		ci, inf := strings.Index(string(b), "context inspect"), strings.Index(string(b), "info ")
		if ci < 0 {
			t.Errorf("%s: `docker context inspect` was not asked (argv: %s)", tc.name, b)
		}
		// The local endpoint read goes first: a slow `docker info` (an ssh:// remote)
		// must not use up the probe's budget and leave the endpoint empty.
		if ci >= 0 && inf >= 0 && ci > inf {
			t.Errorf("%s: `docker context inspect` must run before `docker info` (argv: %s)", tc.name, b)
		}
	}
}

// A daemon that does not answer `docker info` has no view: the caller keeps the
// daemon row's words and adds nothing.
func TestDaemonViewErrorsWhenInfoFails(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	bin, _ := fakeDockerStderr(t, map[string]string{"info": ""}, map[string]string{"info": "Cannot connect to the Docker daemon"}, map[string]int{"info": 1})
	if _, err := (CLIClient{Bin: bin}).DaemonView(context.Background()); err == nil {
		t.Fatal("want an error when docker info fails")
	}
}

// The probe is cut by its context even when a child keeps the pipe open.
func TestDaemonViewIsBoundedByItsContext(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	bin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 30 &\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (CLIClient{Bin: bin}).DaemonView(ctx); err == nil {
		t.Fatal("want an error from a daemon that never answers")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("probe took %v, want it cut by the context", d)
	}
}
