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
	"log"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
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
	svc   *egress.Service
	audit *egress.Audit
}

// NewServiceEgress is the StepEgress of a running egress service. nil when
// either is missing: then every step is refused (R23).
func NewServiceEgress(svc *egress.Service, audit *egress.Audit) StepEgress {
	if svc == nil || audit == nil {
		return nil
	}
	return &serviceEgress{svc: svc, audit: audit}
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

// errNoEgress: the runner was given no egress service.
var errNoEgress = errors.New("runner: no egress service")

// stepNet is one step box's network: the name the box runs under, and when
// the step reaches any host, its principal and the env that points the box at
// the proxy as that principal.
type stepNet struct {
	name string
	id   string   // the principal; "" = none
	env  []string // StepEnv's whole answer, passed to the box as it is
}

// openNet gets a step box's network ready before the box runs: its name, and
// for a step with hosts a principal bound to that name whose allowlist is
// exactly hosts, with a TTL of the step's limit plus grantGrace. ok is false
// when the step must not start; o says why: need_unmet when there is no egress
// service or it cannot come up (R23), crash when the proxy refuses the grant.
// A principal registered before a refusal is removed again.
func (e *CodeExecutor) openNet(ctx context.Context, hosts []string, limit time.Duration) (n stepNet, o Outcome, ok bool) {
	if e.egress == nil {
		return stepNet{}, Outcome{Class: ClassNeedUnmet, Reason: reasonNoBoxLayer, Err: errNoEgress}, false
	}
	n.name = stepbox.NewName()
	if len(hosts) == 0 {
		// No principal and no proxy env: the box reaches nothing, but it still
		// joins the egress network, which must exist.
		if err := e.egress.Ready(ctx); err != nil {
			return stepNet{}, Outcome{Class: ClassNeedUnmet, Reason: reasonNoBoxLayer, Err: err}, false
		}
		return n, Outcome{}, true
	}
	if limit <= 0 || limit > stepbox.MaxStepTime {
		limit = stepbox.MaxStepTime // what the step box itself applies
	}
	// The principal shares the box name's hex: one id for the box, its egress
	// audit rows and (D4) its broker principal.
	id := "step-" + strings.TrimPrefix(n.name, stepbox.NamePrefix)
	pass, err := e.egress.AddStep(egress.StepGrant{ID: id, Box: n.name, Hosts: slices.Clone(hosts), TTL: limit + grantGrace})
	if err != nil {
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

// closeNet removes a step's principal, once its box is gone, on a fresh
// context bounded by removeStepTimeout (the step's own may be done: CuliBox
// stopping still removes it), then reads its tunnels per host (D16). The
// removal retires the credential at once; an error says only that the wait for
// the audit ran out, so the counts may be short: it is logged (the id and the
// cause, never the credential) and the step's outcome is left as it is. A
// count that cannot be read is logged and gives nil.
func (e *CodeExecutor) closeNet(ctx context.Context, n stepNet) map[string]int {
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
