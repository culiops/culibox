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
// the CLI resolved. DOCKER_CONTEXT beats DOCKER_HOST, which beats the current
// context, so the endpoint is read from the env alone when only DOCKER_HOST is
// set and from `docker context inspect` otherwise.
func TestDaemonViewReadsTheDaemonAndItsEndpoint(t *testing.T) {
	const desktop = "Docker Desktop\ndocker-desktop"
	for _, tc := range []struct {
		name         string
		host, dctx   string
		ctxOut       string
		ctxCode      int
		wantEndpoint string
		wantCtxAsked bool
	}{
		{name: "DOCKER_HOST alone wins, no context call", host: "tcp://203.0.113.5:2376", wantEndpoint: "tcp://203.0.113.5:2376"},
		{name: "current context", ctxOut: "unix:///run/user/1000/docker.sock", wantEndpoint: "unix:///run/user/1000/docker.sock", wantCtxAsked: true},
		{name: "DOCKER_CONTEXT beats DOCKER_HOST", host: "tcp://203.0.113.5:2376", dctx: "remote", ctxOut: "ssh://dev@host.example", wantEndpoint: "ssh://dev@host.example", wantCtxAsked: true},
		{name: "context that cannot be read leaves the endpoint unknown", ctxCode: 1, wantEndpoint: "", wantCtxAsked: true},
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
		if v.OperatingSystem != "Docker Desktop" || v.Name != "docker-desktop" || v.Endpoint != tc.wantEndpoint {
			t.Errorf("%s: view = %+v, want Docker Desktop / docker-desktop / %q", tc.name, v, tc.wantEndpoint)
		}
		b, _ := os.ReadFile(log)
		if asked := strings.Contains(string(b), "context inspect"); asked != tc.wantCtxAsked {
			t.Errorf("%s: asked `docker context inspect` = %v, want %v (argv: %s)", tc.name, asked, tc.wantCtxAsked, b)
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
