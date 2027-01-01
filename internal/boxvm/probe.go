package boxvm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// ExecFunc runs `node -e <script>` inside a box and returns its stdout.
type ExecFunc func(ctx context.Context, script string) (string, error)

// ThrowawayProbe is the ExecFunc doctor and `box setup` hand to ProbeLoopback:
// each script runs in a fresh, removed-on-exit container of image, with the same
// lockdown flags a real box gets and no mounts. It runs node by box.InBoxNode,
// like the checks that run in a real box, so doctor and setup agree with a box
// start on whether a custom image has a usable node. It goes through cli, so the
// global --host/--config args pin it to agent-box's own VM.
func ThrowawayProbe(cli box.CLIClient, image string) ExecFunc {
	return func(ctx context.Context, script string) (string, error) {
		return cli.Run(ctx, ThrowawayArgv(image, ThrowawayOpts{}, script))
	}
}

// ThrowawayOpts shapes a throwaway container that checks a box that is already
// running (#441). The zero value is the doctor's plain throwaway.
type ThrowawayOpts struct {
	Name     string   // --name; also what the container is removed by after a cancelled run
	Network  string   // --network: the box's own network, so it sees what the box sees
	AddHosts []string // the box's --add-host entries
	User     string   // --user, run from / (-w /): box.ProbeUser()
	Stdin    bool     // -i: the script reads stdin (the egress probe's single-use credential)
	// EgressDir, when set, is a box's egress folder on this host: the container has
	// no network (Network is not used), mounts the folder as the box does, and the
	// script's node starts through it (box.ThroughEgress).
	EgressDir string
}

// ThrowawayArgv is the `docker` argv of one throwaway run. With a Name it also
// caps memory and processes, so what the check runs cannot grow without bound.
// The check of a running box uses this instead of an exec into the box because
// the box's network namespace, memory and user are shared with whatever the
// agent left in it: a fresh container on the same network shares none of that
// (#441).
func ThrowawayArgv(image string, o ThrowawayOpts, script string) []string {
	args := []string{"run", "--rm"}
	if o.Stdin {
		args = append(args, "-i")
	}
	if o.Name != "" {
		args = append(args, "--name", o.Name)
	}
	if o.EgressDir != "" {
		args = append(args, box.NoNetworkArgs(o.Name)...)
		args = append(args, "--mount", "type=bind,src="+o.EgressDir+",dst="+box.EgressMountDest+",readonly")
	} else if o.Network != "" {
		args = append(args, "--network", o.Network)
	}
	for _, h := range o.AddHosts {
		args = append(args, "--add-host", h)
	}
	args = append(args, "--cap-drop=ALL", "--security-opt", "no-new-privileges", "--read-only", "--pull=never")
	if o.Name != "" {
		args = append(args, "--memory", "256m", "--memory-swap", "256m", "--pids-limit", "64")
	}
	if o.User != "" {
		args = append(args, "--user", o.User, "-w", "/")
	}
	cmd := []string{box.InBoxNode, "-e", script}
	if o.EgressDir != "" {
		cmd = box.ThroughEgress(cmd...)
	}
	return append(append(args, "--entrypoint", cmd[0], image), cmd[1:]...)
}

// removeTimeout bounds the best-effort removal after a cancelled throwaway run.
const removeTimeout = 10 * time.Second

// ThrowawayRun runs one throwaway container of image shaped by o and returns its
// stdout; stdin goes to the script (o.Stdin says whether it reads any). When the run ends
// because its context did, the container is removed by name on a fresh context,
// best effort: --rm only fires for a container whose client stayed up.
func ThrowawayRun(cli box.CLIClient, image string, o ThrowawayOpts) func(ctx context.Context, script, stdin string) (string, error) {
	return func(ctx context.Context, script, stdin string) (string, error) {
		args := ThrowawayArgv(image, o, script)
		// stdout alone is the answer: `docker run` can warn on stderr (a kernel
		// that cannot limit swap), and the egress probe wants exactly four lines.
		out, err := cli.StdoutInput(ctx, args, stdin)
		if ctx.Err() != nil && o.Name != "" {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
			_, _ = cli.Run(rctx, []string{"rm", "-f", o.Name})
			cancel()
		}
		return out, err
	}
}

// acceptDrain is how long the probe keeps accepting after the box script has
// returned. The kernel completes a TCP handshake before Accept runs, so a
// connection can be queued (even already closed by the client) when exec
// returns; draining synchronously counts every one of them.
const acceptDrain = 200 * time.Millisecond

// probeScript tries the host gateway by name and by address (2 s each, run
// together so a DROP rule costs one timeout) after a DNS positive control.
// Without the control, a box with no network at all would "pass" by blocking
// everything. The port is an integer from our own listener.
func probeScript(port int) string {
	return probeHead(port) +
		`dns.lookup('api.anthropic.com',{family:4},e1=>{console.log(e1?'DNS fail '+e1.code:'DNS ok');` +
		probeTail + `});`
}

// probeBoundScript is probeScript for a bound box, which sits on an internal
// network: no DNS (closed on purpose; the egress probe's ALLOW 200 is the
// positive control) and no host.lima.internal (it does not resolve there), so
// both targets are dialled by address. The first is the lima host gateway, past
// the internal network (spike row c6). The second is the egress gateway on the
// listener's port (spike row c6c): the relay forwards only the egress and
// broker ports, which are already bound on the Mac's 127.0.0.1, so the
// listener's port is never one of them. Both must be BLOCKED.
func probeBoundScript(port int) string {
	return probeHead(port) +
		"Promise.all(['" + LimaHostGateway + "','" + EgressGateway + "'].map(tryc)).then(r=>r.forEach(l=>console.log(l)));"
}

func probeHead(port int) string {
	return `const net=require('net'),dns=require('dns');const port=` + strconv.Itoa(port) + `;` +
		`function tryc(h){return new Promise(r=>{const s=net.connect({host:h,port,timeout:2000});` +
		`s.on('connect',()=>{s.destroy();r('REACHED '+h)});s.on('timeout',()=>{s.destroy();r('BLOCKED '+h+' ETIMEDOUT')});` +
		`s.on('error',e=>r('BLOCKED '+h+' '+e.code))})}`
}

const probeTail = `dns.lookup('host.lima.internal',{family:4},async(e,a)=>{const t=['host.lima.internal'];` +
	`t.push(!e&&a?a:'` + LimaHostGateway + `');(await Promise.all(t.map(tryc))).forEach(l=>console.log(l));})`

// ProbeLoopback proves a box cannot reach a listener on the Mac's 127.0.0.1.
// It passes only when the box's network is alive (DNS ok), at least one attempt
// was BLOCKED, none REACHED, and the listener accepted nothing. Anything else,
// including a probe that could not run, is a failure: the caller refuses the box.
func ProbeLoopback(ctx context.Context, exec ExecFunc) error {
	return probeLoopback(ctx, exec, probeScript, true)
}

// ProbeLoopbackBound is ProbeLoopback for a box on the egress network, whose
// DNS is closed: no DNS control is required (the egress probe's ALLOW 200 is
// the positive control and runs first). It dials the lima host gateway and the
// egress gateway by address, since the box cannot resolve host.lima.internal.
// It still fails on any REACHED, on any accept at the listener, on a probe that
// could not run, and on no BLOCKED.
func ProbeLoopbackBound(ctx context.Context, exec ExecFunc) error {
	return probeLoopback(ctx, exec, probeBoundScript, false)
}

func probeLoopback(ctx context.Context, exec ExecFunc, script func(port int) string, needDNS bool) error {
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return fmt.Errorf("containment check: opening a loopback listener: %w", err)
	}
	defer ln.Close()
	out, execErr := exec(ctx, script(ln.Addr().(*net.TCPAddr).Port))
	// Count accepts after exec returns, on this goroutine: no race with the
	// listener's close, and queued handshakes are still returned by Accept.
	// Fail closed: without the deadline the drain cannot be trusted to count.
	if err := ln.SetDeadline(time.Now().Add(acceptDrain)); err != nil {
		return fmt.Errorf("containment check: setting the accept deadline: %w", err)
	}
	accepted := 0
	for {
		c, err := ln.Accept()
		if err != nil {
			break
		}
		accepted++
		c.Close()
	}
	if accepted > 0 {
		return errors.New("containment check failed: the box can reach the Mac's loopback services; run `culibox doctor`")
	}
	if execErr != nil {
		return fmt.Errorf("containment check could not run in the box: %w", execErr)
	}
	var dnsOK bool
	var blocked, reached int
	var untriedHost, untriedCode string // the first dial that never happened
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "DNS ok"):
			dnsOK = true
		case strings.HasPrefix(line, "BLOCKED "):
			// "BLOCKED <host> <code>". A code that means the dial never happened
			// (out of ports, memory or descriptors) is not a block (#441).
			if f := strings.Fields(line); len(f) == 3 && box.ProbeNoAttempt(f[2]) {
				if untriedHost == "" {
					untriedHost, untriedCode = f[1], f[2]
				}
				continue
			}
			blocked++
		case strings.HasPrefix(line, "REACHED "):
			reached++
		}
	}
	switch {
	case reached > 0:
		return errors.New("containment check failed: the box can reach the Mac's loopback services; run `culibox doctor`")
	case untriedHost != "":
		return fmt.Errorf("containment check inconclusive: the probe could not try %s (%s), so the box may be out of ports or memory; run `culibox doctor`", untriedHost, untriedCode)
	case needDNS && !dnsOK:
		return errors.New("containment check inconclusive: the box has no working DNS, so a blocked loopback proves nothing; run `culibox doctor`")
	case blocked == 0:
		return errors.New("containment check inconclusive: the probe produced no result")
	}
	return nil
}
