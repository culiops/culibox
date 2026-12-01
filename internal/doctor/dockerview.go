package doctor

import (
	"net/url"
	"strings"

	"github.com/culiops/culibox/internal/box"
)

// dockerRequirementsURL is where the requirement that docker sees host files as
// they are is written. The spawn refusal (box.wsHostFilesHint) names the same page.
const dockerRequirementsURL = "https://github.com/culiops/culibox/blob/main/docs/INSTALL.md#requirements"

// dockerHostFilesRow is the "docker host files" row (#119, Linux only): does the
// daemon a boxed spawn talks to see this host's files as they are? A boxed spawn
// compares the workspace's dev:ino on the host with the one in the box after
// `docker run` and refuses on any difference (#108), so a daemon in a VM (Docker
// Desktop for Linux) or on another machine (a remote docker host) refuses every
// boxed spawn. Founder decision 2026-11-05: that stays unsupported, and doctor
// says so before the first spawn. Read from signals that start no container:
//
//   - the daemon says it is Docker Desktop (OperatingSystem or Name): certain;
//   - the endpoint is tcp:// or ssh://: the daemon is not behind this machine's
//     own socket. Loopback (either scheme) is ambiguous (the same machine, or a forward to another
//     one), so it gets a softer line; anything else is a remote host;
//   - a unix socket otherwise: "no sign of" a problem, not a verdict. A rootful or
//     rootless Engine and a userns-remap daemon see host files with the same
//     inode numbers, so they pass (the socket's path is never judged); so does
//     any other local VM that uses a unix socket, which doctor cannot tell apart.
//
// The endpoint is what docker itself resolved (box.DaemonView), never the env.
//
// Every non-pass row is a WARN, as the Linux rows that stop boxed sessions
// (daemon, image, runtimes): the host tier still works there, and a FAIL would
// make `culibox doctor` exit 1 for a user who runs only host sessions. The
// endpoint is shown as its scheme only, since doctor output goes into bug
// reports and a remote host's name is not ours to publish.
func dockerHostFilesRow(v box.DaemonView) Result {
	r := dockerHostFilesVerdict(v)
	if v.EnvSet {
		// `culibox doctor` runs in a shell, and the CuliBox service's own unit does
		// not write DOCKER_HOST or DOCKER_CONTEXT (serviceEnv), though a systemd user
		// manager may still pass them on, so the two can judge different daemons. In
		// the in-app doctor "where doctor ran" is the service itself.
		r.Detail += " (DOCKER_HOST or DOCKER_CONTEXT is set where doctor ran; CuliBox's service and its sessions may not see it and then use the current docker context's daemon; prefer `docker context use`)"
	}
	return r
}

func dockerHostFilesVerdict(v box.DaemonView) Result {
	const ck = "docker host files"
	const remedy = "Not supported: install Docker Engine on this host (see Requirements at " + dockerRequirementsURL + ")."
	if strings.Contains(strings.ToLower(v.OperatingSystem), "docker desktop") || strings.EqualFold(v.Name, "docker-desktop") {
		return Result{Warn, ck, "docker is Docker Desktop: its daemon runs in a VM that does not see host files as they are, so every boxed session is refused. " + remedy}
	}
	// docker prints a normalised endpoint (a DOCKER_HOST with no scheme is
	// tcp://), so these two lines only keep a raw value from reading as "unknown":
	// the same rule, applied here.
	ep := strings.TrimSpace(v.Endpoint)
	if ep != "" && !strings.Contains(ep, "://") && strings.Contains(ep, ":") {
		ep = "tcp://" + ep
	}
	if ep == "" {
		return Result{Pass, ck, "no sign of Docker Desktop (its endpoint could not be read)"}
	}
	u, err := url.Parse(ep)
	if err != nil {
		return Result{Pass, ck, "no sign of Docker Desktop (its endpoint is not one doctor knows)"}
	}
	switch u.Scheme {
	case "unix":
		// Rootful and rootless Engines both land here, and so do other local VMs
		// that use a unix socket, so this is "no sign", not a verdict.
		return Result{Pass, ck, "no sign of Docker Desktop or a remote daemon"}
	case "tcp", "ssh":
		if isLoopbackHost(u.Hostname()) {
			return Result{Warn, ck, "docker is reached over " + u.Scheme + ":// on this machine's loopback address. That may be this machine's own daemon, or a forward to another machine's, which does not see host files as they are and then refuses every boxed session. If boxed sessions are refused, use the local unix socket (DOCKER_HOST or `docker context use`) and see Requirements at " + dockerRequirementsURL + "."}
		}
		return Result{Warn, ck, "docker is a remote daemon (" + u.Scheme + "://, from DOCKER_HOST or the current docker context): it does not see this machine's files as they are, so every boxed session is refused. " + remedy}
	}
	return Result{Pass, ck, "no sign of Docker Desktop (its endpoint is not one doctor knows)"}
}

// isLoopbackHost is true for the names and addresses that mean "this machine":
// localhost, the 127.0.0.0/8 and ::1 loopbacks, and the unspecified addresses
// 0.0.0.0 and ::, which a local Engine listening on every interface is reached
// by (measured for 0.0.0.0), so they are ambiguous, never "remote".
func isLoopbackHost(h string) bool {
	h = strings.ToLower(h)
	return h == "localhost" || h == "::1" || h == "::" || h == "0.0.0.0" || strings.HasPrefix(h, "127.")
}
