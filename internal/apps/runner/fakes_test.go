package runner

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/egress"
)

// fakeOut stands in for the runner's safe reader of a step's out/ folder.
type fakeOut struct {
	files map[string][]byte
	errs  map[string]error // a name that fails to read (or to stat) with this error
}

func (f fakeOut) Has(name string) (bool, error) {
	if err := f.errs[name]; err != nil {
		return false, err
	}
	_, ok := f.files[name]
	return ok, nil
}

func (f fakeOut) Read(name string, max int64) ([]byte, error) {
	if err := f.errs[name]; err != nil {
		return nil, err
	}
	b, ok := f.files[name]
	if !ok {
		return nil, fmt.Errorf("read %s: %w", name, fs.ErrNotExist)
	}
	if int64(len(b)) > max {
		return nil, ErrOutputTooLarge
	}
	return b, nil
}

func mustRead(t interface {
	Helper()
	Fatal(...any)
}, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// fakeEgress plays the egress layer's step principals (StepEgress): it keeps
// the live grants, logs every call in order, and answers each principal's
// tunnel counts with one tunnel per host of its grant unless counts is set.
type fakeEgress struct {
	mu      sync.Mutex
	calls   []string // "ready", "add <id>", "env <id>", "remove <id>", "counts <id>"
	live    map[string]egress.StepGrant
	grants  []egress.StepGrant // every grant made, in order
	extra   []string           // more env StepEnv hands out
	counts  map[string]int     // nil = one per host of the grant
	removed map[string]egress.StepGrant

	readyErr, addErr, envErr, removeErr, countsErr error
	verifyErr, openErr                             error
	sockets                                        bool     // as on Linux: a socket for each box, no network
	verified                                       []string // the boxes Verify was asked about
	readyErrs                                      []error  // the next answers of Ready, before readyErr
	verifies                                       int      // Verify calls
	onEnv                                          func()   // runs inside StepEnv (a test ends the caller's context there)
}

func newFakeEgress() *fakeEgress {
	return &fakeEgress{live: map[string]egress.StepGrant{}, removed: map[string]egress.StepGrant{}}
}

func (f *fakeEgress) log(c string) {
	f.calls = append(f.calls, c)
}

func (f *fakeEgress) Ready(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("ready")
	if len(f.readyErrs) > 0 {
		err := f.readyErrs[0]
		f.readyErrs = f.readyErrs[1:]
		return err
	}
	return f.readyErr
}

// testNetwork is the egress network the fake reports.
const testNetwork = "agent-box-egress-test"

func (f *fakeEgress) Network() string {
	if f.sockets {
		return box.NoNetwork
	}
	return testNetwork
}

func (f *fakeEgress) OpenBox(name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("open " + name)
	return "/data/egress/b/" + strings.TrimPrefix(name, stepbox.NamePrefix), f.openErr
}

func (f *fakeEgress) CloseBox(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("close " + name)
}

func (f *fakeEgress) Verify(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("verify")
	f.verified = append(f.verified, name)
	f.verifies++
	return f.verifyErr
}

func (f *fakeEgress) verifyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verifies
}

func (f *fakeEgress) AddStep(g egress.StepGrant) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("add " + g.ID)
	if f.addErr != nil {
		return "", f.addErr
	}
	g.Hosts = slices.Clone(g.Hosts)
	f.live[g.ID] = g
	f.grants = append(f.grants, g)
	return "pw-" + strings.TrimPrefix(g.ID, "step-"), nil
}

// proxyURL is the HTTPS_PROXY value of a principal.
func proxyURL(id, pass string) string { return "http://" + id + ":" + pass + "@172.29.72.1:3129" }

func (f *fakeEgress) StepEnv(ctx context.Context, id, pass string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("env " + id)
	if f.onEnv != nil {
		f.onEnv()
	}
	if f.envErr != nil {
		return nil, f.envErr
	}
	u := proxyURL(id, pass)
	return append([]string{"HTTPS_PROXY=" + u, "https_proxy=" + u, "NO_PROXY=localhost,127.0.0.1,::1",
		"no_proxy=localhost,127.0.0.1,::1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CHECKPOINT_DISABLE=1",
		"NODE_USE_ENV_PROXY=1"}, f.extra...), nil
}

// RemoveStep retires the principal even when it reports an error, as the
// real one does (the error says only that the audit wait ran out).
func (f *fakeEgress) RemoveStep(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("remove " + id)
	if g, ok := f.live[id]; ok {
		f.removed[id] = g
		delete(f.live, id)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.removeErr
}

func (f *fakeEgress) TunnelCounts(id string) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("counts " + id)
	if f.countsErr != nil {
		return nil, f.countsErr
	}
	if f.counts != nil {
		return maps.Clone(f.counts), nil
	}
	out := map[string]int{}
	g, ok := f.removed[id]
	if !ok {
		g = f.live[id]
	}
	for _, h := range g.Hosts {
		out[h]++
	}
	return out, nil
}

// boundTo is the live grant bound to box name, if any.
func (f *fakeEgress) boundTo(name string) (egress.StepGrant, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.live {
		if g.Box == name {
			return g, true
		}
	}
	return egress.StepGrant{}, false
}

func (f *fakeEgress) liveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.live)
}

func (f *fakeEgress) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeEgress) grantList() []egress.StepGrant {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.grants)
}

// fakeBroker plays the credential broker's step principals (StepBroker): it
// keeps the live grants and logs every call in order.
type fakeBroker struct {
	mu        sync.Mutex
	calls     []string // "access <id>", "end <id>"
	live      map[string]BrokerGrant
	grants    []BrokerGrant
	accessErr error
	onEnd     func() // runs inside EndStep
}

func newFakeBroker() *fakeBroker { return &fakeBroker{live: map[string]BrokerGrant{}} }

// fakeAccess is what the fake hands a step for its principal.
func fakeAccess(id string) stepbox.BrokerAccess {
	return stepbox.BrokerAccess{
		Mounts: []box.Mount{{Host: "/data/broker/binding-0123456789ab", Box: broker.BoxDir}},
		Env:    []string{"AWS_CONFIG_FILE=" + broker.BoxDir + "/aws-config", broker.TokenEnv + "=tok-" + id},
	}
}

func (f *fakeBroker) StepAccess(g BrokerGrant) (stepbox.BrokerAccess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "access "+g.ID)
	if f.accessErr != nil {
		return stepbox.BrokerAccess{}, f.accessErr
	}
	g.AWS, g.GitHub = slices.Clone(g.AWS), slices.Clone(g.GitHub)
	f.live[g.ID] = g
	f.grants = append(f.grants, g)
	return fakeAccess(g.ID), nil
}

func (f *fakeBroker) EndStep(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "end "+id)
	delete(f.live, id)
	if f.onEnd != nil {
		f.onEnd()
	}
}

// Refused: the fake's principals are never refused.
func (f *fakeBroker) Refused(string) error { return nil }

// NotLimited: the fake's principals get what their connections give by themselves.
func (f *fakeBroker) NotLimited(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.live[id].AWS, func(a StepAWS) bool { return !a.Narrowed })
}

// SignedOut: the fake's principals are never signed out.
func (f *fakeBroker) SignedOut(string) []string { return nil }

func (f *fakeBroker) boundTo(name string) (BrokerGrant, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.live {
		if g.Box == name {
			return g, true
		}
	}
	return BrokerGrant{}, false
}

func (f *fakeBroker) liveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.live)
}

func (f *fakeBroker) grantList() []BrokerGrant {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.grants)
}

func (f *fakeBroker) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// fakeFeedback stands in for the store's feedback read (RunStore.FeedbackFor)
// in front of the real store: it answers from list (ignoring the limit, so a
// test can see the snapshot's own cap), or fails with err, and notes the limit
// it was asked for.
type fakeFeedback struct {
	RunStore
	mu     sync.Mutex
	list   []store.Feedback
	err    error
	limits []int
}

func (f *fakeFeedback) FeedbackFor(instanceID string, limit int) ([]store.Feedback, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.limits = append(f.limits, limit)
	if f.err != nil {
		return nil, f.err
	}
	return slices.Clone(f.list), nil
}
