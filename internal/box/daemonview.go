package box

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// DaemonView is what the docker CLI says about the daemon a boxed spawn would
// talk to, read without starting a container (#119): the daemon's own words for
// itself, and the endpoint the CLI resolved.
type DaemonView struct {
	// OperatingSystem and Name are `docker info`'s fields of those names
	// ("Docker Desktop" / "docker-desktop" on Docker Desktop; a Linux
	// distribution and the host's name on a local Engine).
	OperatingSystem, Name string
	// Endpoint is the daemon's address as the CLI resolves it: DOCKER_CONTEXT's
	// context, else DOCKER_HOST, else the current context's. "" = could not be
	// read (the view is still good for the two fields above).
	Endpoint string
}

// DaemonView asks `docker info` for the daemon's own words and resolves the
// endpoint. Read-only and cheap; callers bound it with ProbeTimeout. WaitDelay
// as in Ping, so a child that holds the pipe cannot hold the probe past ctx. An
// error means the daemon gave no answer: the caller adds nothing beyond what
// Ping already said.
func (c CLIClient) DaemonView(ctx context.Context) (DaemonView, error) {
	cmd := c.command(ctx, "info", "--format", "{{.OperatingSystem}}\n{{.Name}}")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // docker exited 0; a child kept the pipe
	}
	if err != nil {
		var stderr string
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = strings.TrimSpace(string(ee.Stderr))
		}
		if ctx.Err() != nil {
			return DaemonView{}, fmt.Errorf("docker info: %w", ctx.Err())
		}
		return DaemonView{}, fmt.Errorf("docker info: %w: %s", err, stderr)
	}
	osName, name, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return DaemonView{
		OperatingSystem: strings.TrimSpace(osName),
		Name:            strings.TrimSpace(name),
		Endpoint:        c.endpoint(ctx),
	}, nil
}

// endpoint resolves the address the CLI would use, in the CLI's own order:
// DOCKER_CONTEXT, then DOCKER_HOST, then the current context. Only the first
// and last need `docker context inspect`, which does not touch the daemon. "" on
// any failure: an endpoint nobody could read is not evidence of anything.
func (c CLIClient) endpoint(ctx context.Context) string {
	if os.Getenv("DOCKER_CONTEXT") == "" {
		if h := os.Getenv("DOCKER_HOST"); h != "" {
			return h
		}
	}
	cmd := c.command(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return ""
	}
	return strings.TrimSpace(string(out))
}
