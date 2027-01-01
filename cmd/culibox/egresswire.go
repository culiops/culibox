package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxaddr"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/session"
)

// The egress service is the only implementation of session.EgressHooks, and
// lets a running session's policy change (#95).
var (
	_ session.EgressHooks       = (*egress.Service)(nil)
	_ session.EgressPolicyHooks = (*egress.Service)(nil)
)

// bootReadyTimeout bounds bringing the listener up at boot for a network that
// already exists.
const bootReadyTimeout = 30 * time.Second

// egressService is the running egress proxy and what the rest of serve needs
// from it.
type egressService struct {
	Svc   *egress.Service                      // installed on the session manager and the box layer
	Stats func(id string) (egress.Stats, bool) // behind the egress object of GET /api/sessions/{id}/aws
	Drain func(context.Context)                // lets open tunnels finish before Stop (#362)
	Stop  func(context.Context)
	Audit *egress.Audit // the audit store the retention job prunes; closed by Stop
}

// egressLookup is the proxy's view of a session. It reads the registry through
// get (Manager.Get, which takes the manager lock for the map read only) and the
// session's own lock for Exited and the live egress policy (#95: a profile
// edit changes it); the proxy calls it with none of its own locks held, so
// neither lock order is ever inverted. A session that has left the registry is
// unknown, which the proxy refuses.
func egressLookup(get func(id string) (*session.Session, bool)) egress.Lookup {
	return func(id string) (egress.SessionView, bool) {
		s, ok := get(id)
		if !ok {
			return egress.SessionView{}, false
		}
		allow, open := s.EgressPolicy()
		return egress.SessionView{Nonce: s.EgressNonce, Box: s.Box, Boxed: s.Runtime == config.RuntimeBox,
			Live: !s.Exited(), AWS: s.AWS, AWSConns: s.AWSConns, GitHub: s.GitHub, Tokens: s.Tokens, PATs: s.PATs,
			EgressAllow: allow, EgressOpen: open}, true
	}
}

// applyProfiles is the profile manager's apply: the launcher gets the merged
// profile set, then every running bound boxed session re-reads its profile's
// egress policy (#95). The profile manager calls it at construction (boot) and
// after every save and delete.
func applyProfiles(l *launcher.AgentLauncher, m *session.Manager) func([]config.AgentConfig) {
	return func(list []config.AgentConfig) {
		l.SetAgents(list)
		m.RefreshEgress()
	}
}

// The launcher answers a running session's current profile policy (#95).
var _ session.EgressLiveResolver = (*launcher.AgentLauncher)(nil)

// egressServiceOptions is the service configuration. Linux: an internal-only
// network on which boxes cannot reach each other, loopback kept off the proxy,
// and the one env var the measured gate G2 needs for plain Node fetch to honour
// HTTPS_PROXY. The other measured env (hooks.go measuredEnv) is added by the
// service itself.
//
// darwin (option (c)): the same internal network, no icc, on the fixed
// boxvm.EgressSubnet with docker told the gateway (boxvm.EgressGateway), so the
// address the VM's INPUT rules name is the one the network has. An --internal
// network has no route out, so boxes reach the proxy and the broker only through
// the VM relay (boxvm.Relay) listening on that gateway; startEgress hooks it on
// the network. The proxy still listens on the Mac's 127.0.0.1, and boxes dial
// the gateway as on Linux, so there is no host alias and no extra NO_PROXY entry.
func egressServiceOptions(cfg config.Config, goos string, proxy *egress.Proxy, d egress.Docker) egress.ServiceOptions {
	o := egress.ServiceOptions{
		Proxy:    proxy,
		Docker:   d,
		GOOS:     goos,
		Instance: cfg.BoxInstance(),
		Port:     cfg.EgressPortOrDefault(),
		Want:     egress.Want{Internal: true, NoICC: true},
		NoProxy:  "localhost,127.0.0.1,::1",
		ExtraEnv: []string{"NODE_USE_ENV_PROXY=1"},
		// Only for the overlap WARN: the proxy reads each session's own
		// spawn-time entries through the lookup.
		StaticTokens: cfg.StaticTokens,
	}
	if goos == "darwin" {
		o.Want = egress.Want{Internal: true, NoICC: true, Subnet: boxvm.EgressSubnet, Gateway: boxvm.EgressGateway}
	}
	return o
}

// bridgeBoxes picks, from `docker ps --format '{{.Names}}\t{{.Networks}}'`
// output, every box whose network set is not exactly {network}.
func bridgeBoxes(psOut, network string) []string {
	var out []string
	for _, line := range strings.Split(psOut, "\n") {
		name, nets, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || name == "" {
			continue
		}
		if nets != network {
			out = append(out, name)
		}
	}
	return out
}

// warnBridgeBoxes logs the boxes of this instance whose network is not the one a
// new box gets: still on the old bridge (or on it as well as the egress network),
// or on any network where new boxes have none (network "none", Linux). They keep
// running; new spawns into them are refused while they run sessions, and they are
// recreated when idle. A docker error is logged, never fatal.
func warnBridgeBoxes(ctx context.Context, d egress.Docker, instance, network string) {
	out, err := d.Run(ctx, []string{"ps", "--filter", "label=" + egress.InstanceLabel + "=" + instance,
		"--format", "{{.Names}}\t{{.Networks}}"})
	if err != nil {
		log.Printf("egress: could not list boxes to check their network: %v", err)
		return
	}
	names := bridgeBoxes(out, network)
	if len(names) > 0 && network == box.NoNetwork {
		log.Printf("egress: boxes of an earlier CuliBox still have a network (new spawns in them are refused while they run sessions; recreated when idle): %s",
			strings.Join(names, ", "))
	} else if len(names) > 0 {
		log.Printf("egress: boxes still outside %s (new spawns in them are refused while they run sessions; recreated when idle): %s",
			network, strings.Join(names, ", "))
	}
}

// newBoxAddrs is the box-address cache for one instance: a box's address on that
// instance's egress network, from docker inspect through d (on macOS the client
// pinned to the colima VM). The lookups run under the daemon's own context with
// their own timeout (boxaddr.LookupTimeout), never under a request's.
func newBoxAddrs(d egress.Docker, instance string) *boxaddr.Cache {
	network := egress.NetworkName(instance)
	return boxaddr.New(context.Background(), func(ctx context.Context, name string) (netip.Addr, error) {
		return egress.BoxAddr(ctx, d, name, network)
	}, time.Now)
}

// proxyStartFailure is the boot line for a proxy that could not start on an
// existing network. A Linux bind conflict has just been logged in full by Ready
// (once is the point of it), so the line leaves the error out then.
func proxyStartFailure(network string, err error) string {
	var bc *egress.BindConflictError
	if errors.As(err, &bc) {
		return fmt.Sprintf("egress: network %s exists but the proxy could not start; fenced sessions are refused until it can", network)
	}
	return fmt.Sprintf("egress: network %s exists but the proxy could not start (%v); fenced sessions are refused until it can", network, err)
}

// startEgress builds the egress proxy: the persisted HMAC secret (its own file,
// not the broker's), the audit store, and the lazy network + listener service.
// On Linux each box gets a socket of its own when it starts, and nothing else
// listens, but for boxes of an earlier CuliBox (oldNetwork). On macOS nothing
// listens yet unless the egress network already exists (a restored
// daemon: live fenced sessions must keep working); otherwise the first fenced
// spawn creates it. A failure here is not fatal for the daemon: without egress
// control fenced boxes refuse to spawn, which is the fail-closed state.
func startEgress(dataDir string, layer *boxLayer, cfg config.Config, goos string,
	get func(id string) (*session.Session, bool)) (*egressService, error) {
	sec, err := auth.NewCookieAuth(filepath.Join(dataDir, "egress.secret"))
	if err != nil {
		return nil, fmt.Errorf("egress secret: %w", err)
	}
	// Fail closed: tokens are HMACs under this key, and an empty or short key
	// would make them forgeable.
	if n := len(sec.Secret()); n != 32 {
		return nil, fmt.Errorf("egress secret: want 32 bytes, have %d", n)
	}
	audit, err := egress.OpenAudit(filepath.Join(dataDir, "audit.db"))
	if err != nil {
		return nil, fmt.Errorf("egress audit store: %w", err)
	}
	proxy := egress.New(egress.Options{Secret: sec.Secret(), Lookup: egressLookup(get), Audit: audit, BoxAddrs: layer.addrs})
	opts := egressServiceOptions(cfg, goos, proxy, layer.cli)
	opts.RelayKey = layer.relayKey // zero off darwin; darwin's Ready refuses a zero key
	if goos == "linux" {
		opts.StateRoot = layer.stateRoot // a socket for each box, and no network (#491)
	}
	if goos == "darwin" && layer.vm != nil {
		// Ready runs this on every call, under its lock: the relay is started
		// only after the VM's firewall rules (INPUT and DOCKER-USER) are read back
		// live, and a Ready that fails here refuses the spawn. Nothing else may
		// call Ensure. While it is not listening, Ready first sweeps a relay that
		// is not current (#118), also under its lock.
		relay := &boxvm.Relay{VM: layer.vm, Docker: layer.cli, Image: layer.image, Instance: cfg.BoxInstance(),
			EgressPort: cfg.EgressPortOrDefault(), BrokerPort: cfg.BrokerPortOrDefault(), UID: os.Getuid(), GID: os.Getgid(),
			Key: layer.relayKey}
		opts.AfterNetwork = func(ctx context.Context, n egress.Net) error { return relay.Ensure(ctx, n.Gateway) }
		opts.SweepRelay = relay.RemoveStale
	}
	svc := egress.NewService(opts)
	svc.SweepStepDirs() // no step box outlives a restart; what a crash left of them goes
	// Learn the host's own addresses once now; Ready refreshes them on every
	// call and refuses when they cannot be read, so a failure here only logs.
	if err := svc.RefreshHostAddrs(); err != nil {
		log.Printf("egress: could not read the host's addresses (%v); boxes are refused until they can be", err)
	}

	// A box of an earlier CuliBox that outlived the update keeps its network and
	// listener; the keeper removes both with the last one.
	stopOld := func() {}
	if svc.HasSockets() {
		old := &oldNetwork{svc: svc, docker: layer.cli, hostPorts: oldBoxHostPorts}
		ctx, cancel := context.WithTimeout(context.Background(), bootReadyTimeout)
		defer cancel()
		if !old.pass(ctx) {
			stopOld = old.watch(oldNetworkEvery)
		}
	}

	// Spec correction 10: an existing network means fenced sessions may be
	// running, so the listener comes up now. Otherwise the first fenced spawn
	// creates the network.
	ctx, cancel := context.WithTimeout(context.Background(), bootReadyTimeout)
	defer cancel()
	// darwin: with the VM stopped there is no docker to ask and no fenced session
	// running; the first fenced spawn's Ready runs after prepare started the VM.
	if !svc.HasSockets() && !layer.vmStopped(ctx) && svc.Exists(ctx) {
		if _, err := svc.Ready(ctx); err != nil {
			log.Print(proxyStartFailure(svc.Network(), err))
		}
	}
	return &egressService{
		Svc:   svc,
		Audit: audit,
		Stats: proxy.Stats,
		Drain: svc.Drain,
		Stop: func(ctx context.Context) {
			stopOld()
			// Close blocks until every tunnel is audited (or ctx ends); only then
			// is the audit handle closed, so no tunnel's row is lost to a closed store.
			svc.Close(ctx)
			_ = audit.Close()
		},
	}, nil
}
