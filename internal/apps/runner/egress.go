package runner

// This file gives each step box its own egress principal (D15, D2): before
// the box runs, a principal whose allowlist is exactly the step's hosts is
// registered with the egress proxy and bound to the box's name; the box gets
// the proxy env of that principal; after the box is gone the principal is
// removed and its tunnels counted (D16). With no egress service no step runs
// (R23): a step box is never started unfenced.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/egress"
)

// StepEgress is what a step needs of the egress layer. NewServiceEgress is the
// real one.
type StepEgress interface {
	// Ready brings the egress network and the proxy's listener up.
	Ready(ctx context.Context) error
	// AddStep registers a step principal and returns its password.
	AddStep(g egress.StepGrant) (string, error)
	// StepEnv is the env that points a box at the proxy as that principal.
	StepEnv(ctx context.Context, id, pass string) ([]string, error)
	// RemoveStep retires the principal and waits, bounded by ctx, until its
	// tunnels are all in the audit; the error is ctx's when it ran out first.
	RemoveStep(ctx context.Context, id string) error
	// TunnelCounts is the principal's allowed tunnels per host.
	TunnelCounts(id string) (map[string]int, error)
	// Verify is the containment check every new session box passes, for the step
	// box name (whose socket is open, if it has one).
	Verify(ctx context.Context, name string) error
	// Network is the egress network a step box joins; box.NoNetwork when boxes have
	// none (Linux), and then a step's only way out is what OpenBox opens.
	Network() string
	// OpenBox opens step box name's own socket to the proxy and returns the folder
	// the box mounts; CloseBox ends both. Only with box.NoNetwork.
	OpenBox(name string) (dir string, err error)
	CloseBox(name string)
}

// reasonNoBoxLayer is the need_unmet reason of a step refused because the box
// layer (its egress network and proxy) is not there (R23).
const reasonNoBoxLayer = "the box layer is not available"

const (
	// egressReadyTimeout bounds bringing the network and listener up, as the
	// egress layer bounds it for a spawn.
	egressReadyTimeout = 30 * time.Second
	// grantGrace is how long a step principal outlives the step's own time
	// limit before its TTL retires it: the backstop when the runner never
	// removes it (the start of the box, the trust bundle and the removal all
	// come on top of the limit).
	grantGrace = 5 * time.Minute
	// removeStepTimeout bounds the wait for a removed principal's tunnels to be
	// audited (R23: a short bounded wait).
	removeStepTimeout = 10 * time.Second
)

// serviceEgress is StepEgress over the running egress service and its audit
// store.
type serviceEgress struct {
	svc    *egress.Service
	audit  *egress.Audit
	verify func(ctx context.Context, name string) error
}

// NewServiceEgress is the StepEgress of a running egress service, its audit
// store, and the box layer's containment check for step boxes (verify; nil
// refuses every step). nil when the service or the audit is missing: then
// every step is refused (R23).
func NewServiceEgress(svc *egress.Service, audit *egress.Audit, verify func(ctx context.Context, name string) error) StepEgress {
	if svc == nil || audit == nil {
		return nil
	}
	return &serviceEgress{svc: svc, audit: audit, verify: verify}
}

func (s *serviceEgress) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, egressReadyTimeout)
	defer cancel()
	_, err := s.svc.Ready(ctx)
	return err
}

func (s *serviceEgress) AddStep(g egress.StepGrant) (string, error) { return s.svc.Proxy().AddStep(g) }

func (s *serviceEgress) StepEnv(ctx context.Context, id, pass string) ([]string, error) {
	return s.svc.StepEnv(ctx, id, pass)
}

func (s *serviceEgress) RemoveStep(ctx context.Context, id string) error {
	return s.svc.Proxy().RemoveStep(ctx, id)
}

func (s *serviceEgress) TunnelCounts(id string) (map[string]int, error) {
	return s.audit.TunnelCounts(id)
}

// Verify runs the containment check NewServiceEgress was given (the box
// layer's, cmd/culibox stepVerify). With none it refuses: a step never joins
// the egress network unchecked.
func (s *serviceEgress) Verify(ctx context.Context, name string) error {
	if s.verify == nil {
		return fmt.Errorf("%w: no containment check for app step boxes", box.ErrBoxUnavailable)
	}
	return s.verify(ctx, name)
}

func (s *serviceEgress) Network() string {
	if s.svc.HasSockets() {
		return box.NoNetwork
	}
	return s.svc.Network()
}

func (s *serviceEgress) OpenBox(name string) (string, error) {
	return s.svc.BoxDir(name), s.svc.OpenBox(name)
}

func (s *serviceEgress) CloseBox(name string) { s.svc.CloseBox(name) }

// errNoEgress: the runner was given no egress service.
var errNoEgress = errors.New("runner: no egress service")

// stepNet is one step box's network: the name the box runs under, and when
// the step reaches any host, its principal and the env that points the box at
// the proxy as that principal.
type stepNet struct {
	name    string
	network string   // the egress layer's network, which the box joins (M3)
	dir     string   // the folder with the box's own socket; "" = none
	id      string   // the principal; "" = none
	env     []string // StepEnv's whole answer, passed to the box as it is
}

// ContainmentCheck is a run's one containment check (I1): the check every new
// session box passes (StepEgress.Verify: the egress probe, and the loopback
// check on darwin) runs before the run's first step box joins the egress
// network; once it passed, the run's later steps rely on it. A failure is not
// kept, so the next step checks again. A nil *ContainmentCheck (a step run
// outside a run) checks for that step alone.
type ContainmentCheck struct {
	mu     sync.Mutex
	passed bool
}

// check runs eg.Verify for the step box name unless c already passed.
func (c *ContainmentCheck) check(ctx context.Context, eg StepEgress, name string) error {
	if c == nil {
		return eg.Verify(ctx, name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.passed {
		return nil
	}
	if err := eg.Verify(ctx, name); err != nil {
		return err
	}
	c.passed = true
	return nil
}

// containmentRefused is the outcome of a step whose containment check failed:
// need_unmet, with the session path's own refusal as the reason when the
// check gave one (box.ErrBoxUnavailable, which carries the darwin recreate
// hint), else reasonNoBoxLayer.
func containmentRefused(err error) Outcome {
	reason := reasonNoBoxLayer
	if errors.Is(err, box.ErrBoxUnavailable) {
		reason = err.Error()
	}
	return Outcome{Class: ClassNeedUnmet, Reason: reason, Err: err}
}

// openNet gets a step box's network ready before the box runs: the egress
// network up (Ready), the containment check passed (cc), the box's name, and
// for a step with hosts a principal bound to that name whose allowlist is
// exactly hosts, with a TTL of the step's limit plus grantGrace. ok is false
// when the step must not start; o says why: need_unmet when there is no egress
// service, it cannot come up (R23) or the check fails (I1), crash when the
// proxy refuses the grant. A principal registered before a refusal is removed
// again. The check runs before the principal is made, so its time is never
// taken from the principal's TTL.
//
// Where boxes have no network (Linux), a step with hosts gets a socket of its
// own, opened before the check, which goes through it; a step with none gets no
// way out at all, so nothing is left to check. Every refusal closes the socket.
func (e *CodeExecutor) openNet(ctx context.Context, hosts []string, limit time.Duration, cc *ContainmentCheck) (n stepNet, o Outcome, ok bool) {
	return e.openNetAs(ctx, stepbox.NewName(), hosts, stepTTL(limit), cc)
}

// openNetAs is openNet for a box whose name the caller already has (an Open
// session's box is named after its folder: ab-step-<folder id>) and whose
// principal's lifetime is ttl as it stands.
func (e *CodeExecutor) openNetAs(ctx context.Context, name string, hosts []string, ttl time.Duration, cc *ContainmentCheck) (n stepNet, o Outcome, ok bool) {
	if e.egress == nil {
		return stepNet{}, Outcome{Class: ClassNeedUnmet, Reason: reasonNoBoxLayer, Err: errNoEgress}, false
	}
	if err := e.egress.Ready(ctx); err != nil {
		return stepNet{}, Outcome{Class: ClassNeedUnmet, Reason: reasonNoBoxLayer, Err: err}, false
	}
	n.name, n.network = name, e.egress.Network()
	if n.network == box.NoNetwork {
		if len(hosts) == 0 {
			return n, Outcome{}, true
		}
		dir, err := e.egress.OpenBox(name)
		if err != nil {
			return stepNet{}, Outcome{Class: ClassNeedUnmet, Reason: "the step's way out to the network could not be opened", Err: err}, false
		}
		n.dir = dir
	}
	if err := cc.check(ctx, e.egress, name); err != nil {
		e.closeNet(ctx, n)
		return stepNet{}, containmentRefused(err), false
	}
	if len(hosts) == 0 {
		// No principal and no proxy env: the box reaches nothing, but it still
		// joins the egress network, which Ready made sure exists.
		return n, Outcome{}, true
	}
	// The principal shares the box name's hex: one id for the box, its egress
	// audit rows and (D4) its broker principal.
	id := principalID(n.name)
	pass, err := e.egress.AddStep(egress.StepGrant{ID: id, Box: n.name, Hosts: slices.Clone(hosts), TTL: ttl})
	if err != nil {
		e.closeNet(ctx, n)
		return stepNet{}, Outcome{Class: ClassCrash, Reason: "the step's network access could not be set up", Err: err}, false
	}
	n.id = id
	env, err := e.egress.StepEnv(ctx, id, pass)
	if err != nil {
		e.closeNet(ctx, n)
		return stepNet{}, Outcome{Class: ClassNeedUnmet, Reason: reasonNoBoxLayer, Err: err}, false
	}
	n.env = env
	return n, Outcome{}, true
}

// principalID is the principal id of a step box: step-<the box name's hex>,
// one id for the box, its egress principal and its broker principal.
func principalID(boxName string) string {
	return "step-" + strings.TrimPrefix(boxName, stepbox.NamePrefix)
}

// stepTTL is a step principal's lifetime (egress and broker): the step's
// limit as the step box applies it (0 or more than MaxStepTime is
// MaxStepTime), plus grantGrace.
func stepTTL(limit time.Duration) time.Duration {
	if limit <= 0 || limit > stepbox.MaxStepTime {
		limit = stepbox.MaxStepTime // what the step box itself applies
	}
	return limit + grantGrace
}

// closeNet closes a step's own socket, if it has one, and removes its principal,
// once its box is gone, on a fresh
// context bounded by removeStepTimeout (the step's own may be done: CuliBox
// stopping still removes it), then reads its tunnels per host (D16). The
// removal retires the credential at once; an error says only that the wait for
// the audit ran out, so the counts may be short: it is logged (the id and the
// cause, never the credential) and the step's outcome is left as it is. A
// count that cannot be read is logged and gives nil.
func (e *CodeExecutor) closeNet(ctx context.Context, n stepNet) map[string]int {
	if n.dir != "" {
		e.egress.CloseBox(n.name)
	}
	if n.id == "" {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeStepTimeout)
	defer cancel()
	if err := e.egress.RemoveStep(rctx, n.id); err != nil {
		log.Printf("apps: step box %s: its egress principal is retired, but its tunnels were not all recorded in time, so its tunnel counts may be short: %v", n.name, err)
	}
	counts, err := e.egress.TunnelCounts(n.id)
	if err != nil {
		log.Printf("apps: step box %s: reading its egress tunnel counts: %v", n.name, err)
		return nil
	}
	return counts
}
