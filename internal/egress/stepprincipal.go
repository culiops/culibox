package egress

// Step principals (apps D15): each app step box gets its own proxy credential
// whose allowlist is exactly the step's hosts (a code step's declared hosts,
// an agent step's agent API hosts), bound to the step box's address like a
// session, and removed when the step ends. It never gets DefaultAllow and is
// never open, whatever the project's own egress policy: the step's hosts were
// already cut down to the project's ceiling when its needs were resolved.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	boxpkg "github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/hostmatch"
	"github.com/culiops/culibox/internal/sesstoken"
)

// StepGrant is what one step box may reach through the proxy.
type StepGrant struct {
	// ID is step-<16 hex> (NewStepID): the proxy user, and the session id of
	// the step's egress_audit rows. The broker principal of the step uses the
	// same id.
	ID string
	// Box is the step box's container name; a CONNECT is accepted only from its
	// address on the egress network.
	Box string
	// Hosts is the whole allowlist, as exact names or "*.<domain>" patterns in
	// normal form. Port 443 only.
	Hosts []string
	// TTL is the backstop: a principal the runner never removes stops working
	// after it (the step's time limit plus a grace).
	TTL time.Duration
}

var stepIDRe = regexp.MustCompile(`^step-[0-9a-f]{16}$`)

// IsStepID reports whether s has the form of a step principal id.
func IsStepID(s string) bool { return stepIDRe.MatchString(s) }

// NewStepID returns a fresh step principal id: "step-" and 8 random bytes in hex.
func NewStepID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("egress: crypto/rand: " + err.Error())
	}
	return "step-" + hex.EncodeToString(b[:])
}

// stepPrincipal is one registered step. Every field after allow is guarded by
// the proxy's mu. A removed principal stays in Proxy.steps until its last
// tunnel is audited (stepGoneLocked deletes it), so RemoveStep can still wait
// for it and its id is not granted again meanwhile.
type stepPrincipal struct {
	id, box, pass string
	allow         []string
	expires       time.Time
	ttl           *time.Timer // closes its tunnels at expiry; stopped when it is removed
	removed       bool
	tunnels       int           // tunnels registered and not yet audited
	gone          chan struct{} // closed once removed and tunnels is 0
	goneClosed    bool
}

// AddStep registers a step principal and returns its password (random, 64
// hex). It refuses a grant that is not fully specified (an id of the step
// form, its own step box with the id's hex, at least one valid host pattern,
// a TTL) and an id that is already live. The hosts are copied: the caller's slice cannot widen it later.
func (p *Proxy) AddStep(g StepGrant) (string, error) {
	if !IsStepID(g.ID) {
		return "", fmt.Errorf("egress: %q is not a step principal id", g.ID)
	}
	// Its own step box only (as the broker's AddStep): a session box, or
	// another step's, never holds a step credential.
	if !boxpkg.IsStepName(g.Box) || strings.TrimPrefix(g.Box, boxpkg.StepNamePrefix) != strings.TrimPrefix(g.ID, "step-") {
		return "", fmt.Errorf("egress: step %s must run in its own step box, not %q", g.ID, g.Box)
	}
	if g.TTL <= 0 {
		return "", errors.New("egress: a step principal needs a lifetime")
	}
	if len(g.Hosts) == 0 {
		return "", errors.New("egress: a step principal needs at least one host")
	}
	hosts := slices.Clone(g.Hosts)
	for _, h := range hosts {
		if err := hostmatch.ValidPattern(h); err != nil {
			return "", fmt.Errorf("egress: step host %q: %w", h, err)
		}
	}
	sp := &stepPrincipal{id: g.ID, box: g.Box, pass: sesstoken.NewNonce() + sesstoken.NewNonce(), allow: hosts,
		gone: make(chan struct{})}
	var ts []*tunnel
	p.mu.Lock()
	now := p.o.Now()
	for _, old := range p.steps {
		if !now.Before(old.expires) {
			ts = append(ts, p.retireStepLocked(old)...)
		}
	}
	if _, held := p.steps[g.ID]; held { // live, or removed with a tunnel not audited yet
		p.mu.Unlock()
		closeAll(ts)
		return "", fmt.Errorf("egress: step principal %s is still registered", g.ID)
	}
	sp.expires = now.Add(g.TTL)
	p.steps[g.ID] = sp
	// The TTL also ends the tunnels it still holds, not only later CONNECTs.
	sp.ttl = time.AfterFunc(g.TTL, func() {
		p.mu.Lock()
		ts := p.retireStepLocked(sp)
		p.mu.Unlock()
		closeAll(ts)
	})
	// A step box is new: never trust an address cached under its name.
	p.dropBoxLocked(g.Box)
	p.mu.Unlock()
	closeAll(ts)
	return sp.pass, nil
}

// RemoveStep ends step principal id: its credential is refused from now on,
// its open tunnels are closed, and it waits (bounded by ctx) until each of
// them has been written to the audit, so TunnelCounts read after it is
// complete. An id that is not registered is a no-op. The error is ctx's when
// the wait ran out first.
func (p *Proxy) RemoveStep(ctx context.Context, id string) error {
	p.mu.Lock()
	sp, ok := p.steps[id]
	if !ok {
		p.mu.Unlock()
		return nil
	}
	ts := p.retireStepLocked(sp)
	p.mu.Unlock()
	closeAll(ts)
	select {
	case <-sp.gone:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("egress: step %s: tunnels not yet audited: %w", id, ctx.Err())
	}
}

// retireStepLocked flags sp removed (its credential is refused from now on)
// and returns its tunnels for the caller to close once p.mu is released. sp
// leaves Proxy.steps when its last tunnel is audited (stepGoneLocked). Callers
// hold p.mu.
func (p *Proxy) retireStepLocked(sp *stepPrincipal) []*tunnel {
	if sp.removed {
		return nil
	}
	sp.removed = true
	if sp.ttl != nil {
		sp.ttl.Stop()
	}
	p.dropBoxLocked(sp.box)
	var ts []*tunnel
	for t := range p.tunnels {
		if t.step == sp {
			ts = append(ts, t)
		}
	}
	p.stepGoneLocked(sp)
	return ts
}

// stepGoneLocked closes sp.gone and unregisters sp once it is removed and
// holds no tunnel that is not audited yet.
func (p *Proxy) stepGoneLocked(sp *stepPrincipal) {
	if sp.removed && sp.tunnels == 0 && !sp.goneClosed {
		sp.goneClosed = true
		close(sp.gone)
		if p.steps[sp.id] == sp {
			delete(p.steps, sp.id)
		}
	}
}

// stepLiveLocked: sp is still registered and has not expired.
func (p *Proxy) stepLiveLocked(sp *stepPrincipal) bool {
	return p.steps[sp.id] == sp && !sp.removed && p.o.Now().Before(sp.expires)
}

// authenticateStep checks a step credential. Anything wrong (unknown, removed,
// expired, wrong password) is authBad with no id, like a probe: nothing says
// the id was valid.
func (p *Proxy) authenticateStep(user, pass string) (principal, authVerdict) {
	var ts []*tunnel
	p.mu.Lock()
	sp, ok := p.steps[user]
	if ok && !p.stepLiveLocked(sp) {
		ts, ok = p.retireStepLocked(sp), false
	}
	p.mu.Unlock()
	closeAll(ts)
	if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(sp.pass)) != 1 {
		return principal{}, authBad
	}
	return principal{policy: policy{allow: sp.allow}, box: sp.box, key: "step:" + sp.id, step: sp, user: user}, authOK
}

func closeAll(ts []*tunnel) {
	for _, t := range ts {
		t.close()
	}
}

// StepEnv readies the network and listener and returns the env that points a
// step box's tools at the proxy under step principal id with pass, plus the
// measured env (an agent step's host list depends on
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1). Same shape as SpawnEnv.
func (s *Service) StepEnv(ctx context.Context, id, pass string) ([]string, error) {
	if !IsStepID(id) || pass == "" {
		return nil, fmt.Errorf("egress: %q is not a step principal", id)
	}
	return s.proxyEnv(ctx, id, pass)
}

// TunnelCounts is the number of tunnels principal id opened, per host, from
// egress_audit (allowed and allowed_private rows; refusals are not tunnels).
// D16: the proxy cannot count requests inside a tunnel, so this is what the
// engine records next to an app's own request count.
func (a *Audit) TunnelCounts(id string) (map[string]int, error) {
	rows, err := a.db.Query(`SELECT host, count(*) FROM egress_audit
		WHERE session_id = ? AND outcome IN (?, ?) GROUP BY host`, id, string(OutcomeAllowed), string(OutcomeAllowedPrivate))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var h string
		var n int
		if err := rows.Scan(&h, &n); err != nil {
			return nil, err
		}
		out[h] = n
	}
	return out, rows.Err()
}
