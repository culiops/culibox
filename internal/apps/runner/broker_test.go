package runner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
)

// D4: a code step that uses AWS gets a broker principal of its own, made
// before its box runs, bound to its box name (step-<the box's hex>), for the
// connection(s) its sources resolved to and their declared actions; the box
// gets the broker's way to it; the principal is ended after the box is gone,
// on every path. An agent step, or a code step with no AWS source, never.

var demoAWS = []StepAWS{{Connection: "main", Actions: []string{"ce:GetCostAndUsage", "ce:GetTags"}, Narrowed: true, AccountID: "123456789012"}}

// brokerSeen is what the fake box saw of a step's broker principal while it ran.
type brokerSeen struct {
	step  stepbox.Step
	grant BrokerGrant
	bound bool
}

func watchBroker(br *fakeBroker, b *fakeBox, play func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error)) *[]brokerSeen {
	var out []brokerSeen
	b.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		g, ok := br.boundTo(s.Name)
		out = append(out, brokerSeen{step: s, grant: g, bound: ok})
		return play(f, s)
	}
	return &out
}

func TestCodeStepWithAWSGetsItsOwnBrokerPrincipal(t *testing.T) {
	r := newRig(t)
	var rowWhileRunning string
	runs := watchBroker(r.br, r.box, func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		rowWhileRunning = r.stepRow("collect").Principal
		writeDB(t, f.Dir()+"/state/state.db", "collect")
		return stepbox.Result{Name: s.Name}, nil
	})
	cs := r.cs("collect")
	cs.Hosts, cs.AWS = slices.Clone(demoHosts), slices.Clone(demoAWS)
	res := r.runCS(cs)
	if !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if len(*runs) != 1 || !(*runs)[0].bound {
		t.Fatalf("no broker principal bound while the step ran: %+v (calls %q)", *runs, r.br.callList())
	}
	got := (*runs)[0]
	g := got.grant
	if want := "step-" + strings.TrimPrefix(got.step.Name, stepbox.NamePrefix); g.ID != want || g.Box != got.step.Name {
		t.Errorf("grant id %q box %q, want %q bound to %q", g.ID, g.Box, want, got.step.Name)
	}
	// One id for the box, its egress principal and its broker principal.
	if eg := r.eg.grantList(); len(eg) != 1 || eg[0].ID != g.ID {
		t.Errorf("egress principal %+v, want the broker's id %s", eg, g.ID)
	}
	if g.Instance != testInst || g.Project != "demo" || !slices.EqualFunc(g.AWS, demoAWS, equalAWS) {
		t.Errorf("grant %+v", g)
	}
	if limit := time.Duration(cs.Step.Limits.Minutes) * time.Minute; g.TTL <= limit || g.TTL > limit+time.Hour {
		t.Errorf("grant TTL %v, want past the step's %v limit", g.TTL, limit)
	}
	if want := fakeAccess(g.ID); got.step.Broker == nil || !slices.Equal(got.step.Broker.Mounts, want.Mounts) ||
		!slices.Equal(got.step.Broker.Env, want.Env) {
		t.Errorf("the box's broker access %+v, want %+v", got.step.Broker, want)
	}
	if r.br.liveCount() != 0 {
		t.Error("the broker principal is still live after the step")
	}
	if calls := r.br.callList(); !slices.Equal(calls, []string{"access " + g.ID, "end " + g.ID}) {
		t.Errorf("broker calls %q", calls)
	}
	if row := r.stepRow("collect"); row.NotNarrowed {
		t.Errorf("step row %+v: an assume_role step is narrowed", row)
	}
	// F1 review m4: the row names the principal, before the box ran, so the
	// run's minted credentials are found by their session.
	if row := r.stepRow("collect"); rowWhileRunning != g.ID || row.Principal != g.ID {
		t.Errorf("step row principal %q (while running %q), want %s", row.Principal, rowWhileRunning, g.ID)
	}
}

func equalAWS(a, b StepAWS) bool {
	return a.Connection == b.Connection && a.Narrowed == b.Narrowed && slices.Equal(a.Actions, b.Actions) && a.AccountID == b.AccountID
}

// sso_direct mints with no session policy (§8 layer 2 known limit): the step
// row says so (narrowed = 0).
func TestCodeStepSSODirectIsNotNarrowed(t *testing.T) {
	r := newRig(t)
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if row := r.stepRow("collect"); !row.NotNarrowed { // what is left when CuliBox stops now
			t.Errorf("while it runs %+v, want not narrowed", row)
		}
		writeDB(t, f.Dir()+"/state/state.db", "collect")
		return stepbox.Result{}, nil
	}
	cs := r.cs("collect")
	cs.Hosts = slices.Clone(demoHosts)
	cs.AWS = []StepAWS{{Connection: "ro", Actions: []string{"ce:GetCostAndUsage"}, Narrowed: false}}
	if res := r.runCS(cs); !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if row := r.stepRow("collect"); !row.NotNarrowed {
		t.Fatalf("step row %+v, want not narrowed", row)
	}
	// A step that never ran got nothing, and the row says what it got.
	r2 := newNoEgressRig(t)
	r2.exec.broker = r2.br
	cs2 := r2.cs("collect")
	cs2.AWS = cs.AWS
	r2.runCS(cs2)
	if row := r2.stepRow("collect"); row.NotNarrowed {
		t.Fatalf("refused step row %+v, want nothing said to be not narrowed", row)
	}
}

func TestCodeStepWithoutAWSHasNoBroker(t *testing.T) {
	r := newRig(t)
	runs := watchBroker(r.br, r.box, func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{}, nil
	})
	cs := r.cs("report")
	cs.Hosts = slices.Clone(demoHosts) // hosts alone are not AWS
	r.runCS(cs)
	if len(*runs) != 1 {
		t.Fatalf("box ran %d times", len(*runs))
	}
	noBrokerOrAWS(t, (*runs)[0].step)
	if calls := r.br.callList(); len(calls) != 0 {
		t.Fatalf("broker calls %q for a step with no AWS source", calls)
	}
}

// No broker: an AWS step is refused as need_unmet before its box runs, and
// nothing is charged; a principal the broker refuses is a crash. Either way the
// step's egress principal is removed again.
func TestAWSStepRefusedWithoutBroker(t *testing.T) {
	for name, edit := range map[string]func(r *rig){
		"no broker":      func(r *rig) { r.exec.broker = nil },
		"grant refused":  func(r *rig) { r.br.accessErr = errors.New("broker: step connection \"main\": policy too large") },
		"typed nil seam": func(r *rig) { r.exec.broker = NewServiceBroker(broker.Hooks{}, nil, false) },
	} {
		r := newRig(t)
		edit(r)
		ran := false
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			ran = true
			return stepbox.Result{}, nil
		}
		cs := r.cs("collect")
		cs.Hosts, cs.AWS = slices.Clone(demoHosts), slices.Clone(demoAWS)
		res := r.runCS(cs)
		want := ClassNeedUnmet
		if name == "grant refused" {
			want = ClassCrash
		}
		if res.Outcome.Class != want || ran || len(res.Paid) != 0 {
			t.Errorf("%s: outcome %+v, ran %v, paid %v; want %s, no run, no charge", name, res.Outcome, ran, res.Paid, want)
		}
		if want == ClassNeedUnmet && res.Outcome.Reason != reasonNoBroker {
			t.Errorf("%s: reason %q, want %q", name, res.Outcome.Reason, reasonNoBroker)
		}
		if r.eg.liveCount() != 0 || r.br.liveCount() != 0 {
			t.Errorf("%s: egress live %d, broker live %d after a refusal", name, r.eg.liveCount(), r.br.liveCount())
		}
	}
}

// Whatever way the box run fails, the broker principal is ended after.
func TestBrokerPrincipalGoneWhenTheBoxFails(t *testing.T) {
	for name, play := range map[string]func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error){
		"crash": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{Name: s.Name, ExitCode: -1, Fail: stepbox.FailCrash, Reason: "the step box did not run to its end"}, nil
		},
		"never started": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{Name: s.Name, ExitCode: -1, Fail: stepbox.FailCrash, NeverStarted: true, Err: stepbox.ErrNotStarted}, nil
		},
		"timeout": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{Name: s.Name, ExitCode: -1, Fail: stepbox.FailTimeout}, nil
		},
		"exit 1": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{Name: s.Name, ExitCode: 1}, nil
		},
		"error return": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{}, errors.New("stepbox: broker mount target is not allowed")
		},
		"no network": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{}, stepbox.ErrNoNetwork
		},
	} {
		r := newRig(t)
		r.box.run = play
		cs := r.cs("collect")
		cs.Hosts, cs.AWS = slices.Clone(demoHosts), slices.Clone(demoAWS)
		if res := r.runCS(cs); res.Outcome.OK() {
			t.Errorf("%s: outcome ok", name)
		}
		if len(r.br.grantList()) != 1 || r.br.liveCount() != 0 {
			t.Errorf("%s: broker live %d of %d; want it ended", name, r.br.liveCount(), len(r.br.grantList()))
		}
	}
	// A run CuliBox stops mid-step ends it too.
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		cancel()
		return stepbox.Result{Name: s.Name, ExitCode: -1, Fail: stepbox.FailCrash, Stopped: true}, nil
	}
	cs := r.cs("collect")
	cs.Hosts, cs.AWS = slices.Clone(demoHosts), slices.Clone(demoAWS)
	if _, err := r.exec.Run(ctx, cs); err != nil {
		t.Fatal(err)
	}
	if r.br.liveCount() != 0 {
		t.Error("stopped: the broker principal outlived the step")
	}
}

// A run hands the code step that uses the AWS source its connection and the
// source's actions; no other step (the agent, the checker, the report) gets a
// broker principal. sso_direct is not narrowed in the step row.
func TestRunGivesOnlyTheAWSStepItsConnection(t *testing.T) {
	for _, kind := range []string{needs.KindAssumeRole, needs.KindSSODirect} {
		r := newRunRig(t)
		r.project.AWSConnections[0].Kind = kind
		r.confirm()
		row := r.runNow()
		wantRun(t, row, store.StateSucceeded, ClassOK)
		gs := r.br.grantList()
		want := []StepAWS{{Connection: "main", Actions: []string{"ce:GetCostAndUsage", "ce:GetTags"}, Narrowed: kind == needs.KindAssumeRole, AccountID: "123456789012"}}
		if len(gs) != 1 || !slices.EqualFunc(gs[0].AWS, want, equalAWS) || gs[0].Project != "demo" || gs[0].Instance != testInst {
			t.Fatalf("%s: broker grants %+v, want one for collect with %+v", kind, gs, want)
		}
		if eg := r.eg.grantList(); len(eg) == 0 || eg[0].ID != gs[0].ID {
			t.Fatalf("%s: the broker principal %s is not collect's egress principal %+v", kind, gs[0].ID, eg)
		}
		if r.br.liveCount() != 0 {
			t.Fatalf("%s: a broker principal outlived the run", kind)
		}
		steps, err := r.st.ListSteps(row.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			if wantNot := s.Step == "collect" && kind == needs.KindSSODirect; s.NotNarrowed != wantNot {
				t.Errorf("%s: step %s NotNarrowed %v, want %v", kind, s.Step, s.NotNarrowed, wantNot)
			}
		}
	}
}

// The real seam resolves the connection by name from the project's config now,
// refuses one that is gone or whose kind is not the one the needs saw, and
// hands the box the broker's way to the step's principal.
func TestServiceBrokerResolvesTheProjectsConnection(t *testing.T) {
	if NewServiceBroker(broker.Hooks{}, func(string) ([]config.AWSConnection, error) { return nil, nil }, false) != nil {
		t.Fatal("a seam with no broker must be nil")
	}
	root, err := os.MkdirTemp("/tmp", "d4")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, nil, nil)
	h := broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}}
	main := config.AWSConnection{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p",
		RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "us-east-1"}}
	var asked []string
	sb := NewServiceBroker(h, func(project string) ([]config.AWSConnection, error) {
		asked = append(asked, project)
		return []config.AWSConnection{main}, nil
	}, false)
	const name = "ab-step-cdef0123456789ab"
	g := BrokerGrant{ID: "step-cdef0123456789ab", Box: name, Instance: testInst, Project: "demo", AWS: demoAWS, TTL: time.Minute}
	// No approval, or nothing to ask about it: no way to AWS.
	for name, on := range map[string]func(){"nothing to ask": func() {}, "no approval": func() { b.SetApprovals(allowAll{}) }} {
		on()
		if ba, err := sb.StepAccess(g); err == nil || len(ba.Env) != 0 {
			t.Fatalf("%s: StepAccess = %+v, %v; want refused", name, ba, err)
		}
	}
	g.Approval, asked = broker.StepApproval{RequestID: "q", NeedsHash: "h"}, nil
	ba, err := sb.StepAccess(g)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.EndStep(g.ID)
	if !slices.Equal(asked, []string{"demo"}) {
		t.Errorf("connections read for %q, want the step's project", asked)
	}
	dir := filepath.Join(root, "broker", "binding-"+config.Bindings{AWSConns: []config.AWSConnection{main}}.Hash())
	if !slices.Equal(ba.Mounts, []box.Mount{{Host: dir, Box: broker.BoxDir}}) {
		t.Errorf("mounts %+v", ba.Mounts)
	}
	if !slices.ContainsFunc(ba.Env, func(kv string) bool { return strings.HasPrefix(kv, broker.TokenEnv+"=step-cdef0123456789ab.") }) {
		t.Errorf("env %q lacks the step's token", ba.Env)
	}
	for name, aws := range map[string][]StepAWS{
		"gone":             {{Connection: "other", Actions: demoAWS[0].Actions, Narrowed: true}},
		"kind not as seen": {{Connection: "main", Actions: demoAWS[0].Actions, Narrowed: false}},
	} {
		g2 := g
		g2.ID, g2.Box, g2.AWS = "step-0000000000000001", "ab-step-0000000000000001", aws
		_, err := sb.StepAccess(g2)
		if err == nil {
			sb.EndStep(g2.ID)
		}
		if want := map[string]string{"gone": "no longer in this project", "kind not as seen": "changed kind"}[name]; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: StepAccess error %v, want %q", name, err, want)
		}
	}
}

// setAcks stores the instance's own full-access acceptances, as slice F's
// confirm with the box ticked does, with the NeedsHash that confirm stores.
func setAcks(t *testing.T, r *runRig, acks string) {
	t.Helper()
	in, err := r.st.GetInstance(testInst)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.SetConfirmed(testInst, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds,
		NeedsHash: in.NeedsHash, Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: acks}); err != nil {
		t.Fatal(err)
	}
	r.confirm()
}

// A step on an sso_direct connection known to be wider than read-only carries
// the instance's own acceptance of it, and only for that connection and that
// acknowledgement; without one the grant has none (the broker refuses the
// set at mint time).
func TestAWSStepCarriesOnlyTheInstancesOwnAck(t *testing.T) {
	for name, tc := range map[string]struct {
		acks, want string
	}{
		"acked":            {`{"main":"d1"}`, "d1"},
		"no ack":           {`{}`, ""},
		"other connection": {`{"side":"d1"}`, ""},
		"older digest":     {`{"main":"d0"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.project.AWSConnections[0].Kind = needs.KindSSODirect
			r.project.AWSConnections[0].FullAccessAck = "d1"
			setAcks(t, r, tc.acks)
			row := r.runNow()
			wantRun(t, row, store.StateSucceeded, ClassOK)
			gs := r.br.grantList()
			if len(gs) != 1 || len(gs[0].AWS) != 1 || gs[0].AWS[0].Ack != tc.want || gs[0].AWS[0].Narrowed {
				t.Fatalf("grants %+v; want one sso_direct grant with ack %q", gs, tc.want)
			}
			steps, _ := r.st.ListSteps(row.ID)
			for _, s := range steps {
				if s.Step == "collect" && !s.NotNarrowed {
					t.Errorf("collect row narrowed: %+v", s)
				}
			}
		})
	}
}

// The seam hands the broker the connection's acknowledgement only when it is
// the one the instance accepted, and only on sso_direct.
func TestStepConnsPassTheAcceptedAckOnly(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	res := awsprobe.GateResult{State: awsprobe.GateNotReadOnly, Caller: "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Admin_0123456789abcdef",
		Refused: []awsprobe.Verdict{{Pattern: "s3:Put*", Why: "w"}}}
	ack := awsprobe.NewAck(res, "alice", at)
	sso := config.AWSConnection{Name: "sso", AWSBinding: config.AWSBinding{SourceProfile: "p", Region: "us-east-1", Mode: config.AWSModeSSODirect}}
	sso.FullAccessAck = &ack
	other := sso
	other.Name = "sso2"
	main := config.AWSConnection{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p",
		RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "us-east-1"}}
	main.FullAccessAck = &ack // never set on assume_role by config; even so, never passed
	all := []config.AWSConnection{sso, other, main}
	acts := []string{"ce:GetTags"}
	scs, err := stepConns(all, []StepAWS{
		{Connection: "sso", Actions: acts, Ack: ack.Digest(), AccountID: "123456789012"},
		{Connection: "sso2", Actions: acts, AccountID: "123456789012"},
	}, sameAccount)
	if err != nil {
		t.Fatal(err)
	}
	if scs[0].Ack == nil || scs[0].Ack.Digest() != ack.Digest() || scs[1].Ack != nil {
		t.Fatalf("acks %+v %+v; want the accepted one on sso only", scs[0].Ack, scs[1].Ack)
	}
	scs[0].Ack.Refused[0] = "changed"
	if sso.FullAccessAck.Refused[0] != "s3:put*" {
		t.Fatal("the grant's ack must be a copy")
	}
	// An acknowledgement given again since the confirm is another set: none.
	again := awsprobe.NewAck(res, "alice", at.Add(time.Hour))
	sso.FullAccessAck = &again
	if scs, err := stepConns([]config.AWSConnection{sso}, []StepAWS{{Connection: "sso", Actions: acts, Ack: ack.Digest(), AccountID: "123456789012"}}, sameAccount); err != nil || scs[0].Ack != nil {
		t.Fatalf("a re-given acknowledgement was passed: %+v %v", scs, err)
	}
	// Never on a narrowed connection.
	if scs, err := stepConns(all, []StepAWS{{Connection: "main", Actions: acts, Narrowed: true, Ack: ack.Digest(), AccountID: "123456789012"}}, sameAccount); err != nil || scs[0].Ack != nil {
		t.Fatalf("assume_role got an ack: %+v %v", scs, err)
	}
}

// sameAccount is a live-account reader that never touches the host's AWS
// files: every connection is in the fixtures' account.
func sameAccount(config.AWSConnection) (string, error) { return "123456789012", nil }

// N1: the grant re-reads the connection, so it refuses one that points at
// another account than the step's needs were resolved (and confirmed) with,
// on either kind, and one whose account cannot be read or was never known.
func TestStepConnsRefuseAnotherAccount(t *testing.T) {
	main := config.AWSConnection{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p",
		RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "us-east-1"}}
	sso := config.AWSConnection{Name: "sso", AWSBinding: config.AWSBinding{SourceProfile: "p", Region: "us-east-1", Mode: config.AWSModeSSODirect}}
	acts := []string{"ce:GetTags"}
	moved := func(config.AWSConnection) (string, error) { return "210987654321", nil }
	// An error is a refusal whatever string comes with it.
	unreadable := func(config.AWSConnection) (string, error) { return "123456789012", errors.New("no sso_account_id") }
	// Unknown on both sides is not a match.
	unknown := func(config.AWSConnection) (string, error) { return "", nil }
	for name, tc := range map[string]struct {
		c       config.AWSConnection
		aws     StepAWS
		account func(config.AWSConnection) (string, error)
	}{
		"assume_role moved": {main, StepAWS{Connection: "main", Actions: acts, Narrowed: true, AccountID: "123456789012"}, moved},
		"sso_direct moved":  {sso, StepAWS{Connection: "sso", Actions: acts, AccountID: "123456789012"}, moved},
		"unreadable":        {sso, StepAWS{Connection: "sso", Actions: acts, AccountID: "123456789012"}, unreadable},
		"never known":       {main, StepAWS{Connection: "main", Actions: acts, Narrowed: true}, unknown},
	} {
		if scs, err := stepConns([]config.AWSConnection{tc.c}, []StepAWS{tc.aws}, tc.account); err == nil || scs != nil {
			t.Errorf("%s: stepConns = %+v, %v; want refused", name, scs, err)
		}
	}
	if _, err := stepConns([]config.AWSConnection{main}, []StepAWS{{Connection: "main", Actions: acts, Narrowed: true, AccountID: "123456789012"}}, sameAccount); err != nil {
		t.Fatalf("the confirmed account: %v", err)
	}
	// The real reader: an assume_role connection's account is its role's.
	if a, err := ConnAccount(main); err != nil || a != "123456789012" {
		t.Fatalf("ConnAccount = %q, %v", a, err)
	}
}

// N1: a connection repointed to another account after the step's needs were
// checked (unmet) and before its grant is refused at the grant, on the first
// attempt and on the checker's retry (which reuses the first check's
// connections): no broker principal, so nothing can mint, and no box.
func TestStepRefusedWhenTheConnectionMovesBeforeTheGrant(t *testing.T) {
	newBroker := func(t *testing.T, account *atomic.Value) (StepBroker, *broker.Broker) {
		root, err := os.MkdirTemp("/tmp", "n1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(root) })
		b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, nil, nil)
		b.SetApprovals(allowAll{})
		h := broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}}
		sb := NewServiceBroker(h, func(string) ([]config.AWSConnection, error) {
			// The project's config as the grant reads it: the needs (the
			// rig's project) still say 123456789012.
			return []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p",
				RoleARN: "arn:aws:iam::" + account.Load().(string) + ":role/agentbox-agent", Region: "us-east-1"}}}, nil
		}, false)
		return sb, b
	}
	t.Run("first attempt", func(t *testing.T) {
		r := newRunRig(t)
		var account atomic.Value
		account.Store("210987654321")
		sb, _ := newBroker(t, &account)
		cfg := r.runner.cfg
		cfg.Broker = sb
		r.runner = New(cfg)
		row := r.runNow()
		if row.State != store.StateFailed {
			t.Fatalf("run %s/%s", row.State, row.Class)
		}
		if st := r.steps(row.ID)["collect"]; len(st) == 0 || st[len(st)-1].State != store.StateFailed {
			t.Fatalf("collect rows %+v", st)
		}
		if r.callsOf("collect") != 0 {
			t.Fatalf("calls %v: the box ran", r.calls)
		}
		if r.eg.liveCount() != 0 {
			t.Fatal("the egress principal outlived the refusal")
		}
	})
	t.Run("checker retry", func(t *testing.T) {
		r := newRunRig(t)
		var account atomic.Value
		account.Store("123456789012")
		sb, _ := newBroker(t, &account)
		cfg := r.runner.cfg
		cfg.Broker = sb
		r.runner = New(cfg)
		// The checker uses the AWS source too, so its retry needs a grant.
		r.withSteps(func(st *manifest.Step) {
			if st.ID == "check" {
				st.Sources = "demo"
			}
		})
		checks := r.verdicts(`{"check":"retry","message":"again"}`, `{"check":"pass","message":""}`)
		r.play["check"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			// Repointed after the first check ran, before the retry's grant.
			account.Store("210987654321")
			return checks(f, s)
		}
		row := r.runNow()
		if row.State != store.StateFailed {
			t.Fatalf("run %s/%s (%s)", row.State, row.Class, row.Reason)
		}
		if r.callsOf("collect") != 1 || r.callsOf("think") != 2 || r.callsOf("check") != 1 {
			t.Fatalf("calls %v: the retry's checker must be refused before its box", r.calls)
		}
		if st := r.steps(row.ID)["check"]; len(st) != 2 || st[1].State != store.StateFailed {
			t.Fatalf("check rows %+v", st)
		}
	})
}

// A step that needs a connection whose host sign-in has lapsed is an auth
// failure at the grant, before its box runs: the person is asked to sign in,
// and nothing retries (a retry would only meet the same expired token). A
// sign-in the SDK can renew (renewable), a good one and a connection that is
// not an SSO one start normally.
func TestRunTimeExpiredIsAuthNoLoop(t *testing.T) {
	newRig := func(t *testing.T, state broker.SignIn, asks *atomic.Int32) *runRig {
		root, err := os.MkdirTemp("/tmp", "e4")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(root) })
		b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, nil, nil)
		b.SetApprovals(allowAll{})
		h := broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}}
		sb := NewServiceBroker(h, func(string) ([]config.AWSConnection, error) {
			return []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "host-main",
				RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "us-east-1"}}}, nil
		}, false).(*serviceBroker)
		sb.signIn = func(_ context.Context, c config.AWSConnection, _ time.Time) broker.SignIn {
			if c.SourceProfile != "host-main" {
				t.Errorf("sign-in read for profile %q, want the connection's source profile", c.SourceProfile)
			}
			asks.Add(1)
			return state
		}
		r := newRunRig(t)
		cfg := r.runner.cfg
		cfg.Broker = sb
		r.runner = New(cfg)
		return r
	}
	for _, st := range []broker.SignIn{{State: broker.SignInExpired}, {State: broker.SignInNever}} {
		t.Run(string(st.State), func(t *testing.T) {
			var asks atomic.Int32
			r := newRig(t, st, &asks)
			row := r.runNow()
			if row.State != store.StateFailed || row.Class != string(ClassAuth) {
				t.Fatalf("run %s/%s (%s); want failed/auth", row.State, row.Class, row.Reason)
			}
			collect := r.steps(row.ID)["collect"]
			if len(collect) != 1 || collect[0].State != store.StateFailed || collect[0].Class != string(ClassAuth) ||
				!strings.Contains(collect[0].Reason, "sign in") || !strings.Contains(collect[0].Reason, `"main"`) {
				t.Fatalf("collect rows %+v; want one failed/auth row that asks to sign in", collect)
			}
			if r.callsOf("collect") != 0 || r.callsOf("think") != 0 {
				t.Fatalf("calls %v: a box ran", r.calls)
			}
			if asks.Load() != 1 {
				t.Fatalf("sign-in read %d times; want once, no loop", asks.Load())
			}
			if r.eg.liveCount() != 0 {
				t.Fatal("the egress principal outlived the refusal")
			}
		})
	}
	for _, st := range []broker.SignIn{{State: broker.SignInRenewable}, {State: broker.SignedIn, Until: time.Now().Add(time.Hour)}, {State: broker.SignInNotSSO}} {
		t.Run("starts on "+string(st.State), func(t *testing.T) {
			var asks atomic.Int32
			r := newRig(t, st, &asks)
			row := r.runNow()
			if r.callsOf("collect") != 1 {
				t.Fatalf("run %s/%s (%s) calls %v; want the step to start", row.State, row.Class, row.Reason, r.calls)
			}
		})
	}
}

// failMinter is the broker's minter when the host's sign-in is over: every
// mint fails the way the real one does (err), and it counts the attempts.
type failMinter struct {
	err error
	n   atomic.Int32
}

func (m *failMinter) Mint(context.Context, broker.MintInput) (broker.Creds, error) {
	m.n.Add(1)
	return broker.Creds{}, m.err
}

// nopRec drops the broker's audit rows.
type nopRec struct{}

func (nopRec) Record(broker.Row) error { return nil }

// anyBox says every request came from the box it claims (the macOS address check).
type anyBox struct{}

func (anyBox) SourceOK(context.Context, string, netip.Addr) bool { return true }

// A sign-in that reads as renewable passes the grant (the SDK refreshes it on
// the mint), but the refresh can fail: an IAM Identity Center session that
// ended still leaves a refresh token behind, and a session can lapse in the
// middle of a step. The real broker, asked to mint inside the step, marks the
// connection as waiting on a human sign-in; the step then ends as auth, not
// crash, and nothing retries.
func TestStepSignedOutDuringTheRunIsAuthNoLoop(t *testing.T) {
	// play is what the step's box returns after its mint; cancel, when set,
	// is called there too (CuliBox stopping mid-step).
	type stepEnding struct {
		res    stepbox.Result
		cancel bool
	}
	runAs := func(t *testing.T, mintErr error, end stepEnding) (row store.Run, r *runRig, m *failMinter, h broker.Hooks, stepID string, status int) {
		root, err := os.MkdirTemp("/tmp", "e4m")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(root) })
		m = &failMinter{err: mintErr}
		b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, m, nopRec{})
		b.SetApprovals(allowAll{})
		b.SetBoxSource(anyBox{})
		h = broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}}
		sb := NewServiceBroker(h, func(string) ([]config.AWSConnection, error) {
			return []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "host-main",
				RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "us-east-1"}}}, nil
		}, false).(*serviceBroker)
		// The grant sees a token the SDK can refresh.
		sb.signIn = func(context.Context, config.AWSConnection, time.Time) broker.SignIn {
			return broker.SignIn{State: broker.SignInRenewable, Until: time.Now().Add(-time.Hour), Refreshable: true}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r = newRunRig(t)
		cfg := r.runner.cfg
		cfg.Broker = sb
		r.runner = New(cfg)
		r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			tok, _ := envValue(s.Broker.Env, broker.TokenEnv)
			stepID = "step-" + strings.TrimPrefix(s.Name, box.StepNamePrefix)
			req := httptest.NewRequest(http.MethodPost, "/v1/credentials", strings.NewReader(`{"name":"main"}`))
			req.RemoteAddr = "100.64.0.9:4000"
			req.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			b.Handler().ServeHTTP(w, req)
			status = w.Code
			if end.cancel {
				cancel()
			}
			return end.res, nil
		}
		row, err = r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
		if err != nil && row.ID == "" {
			t.Fatalf("Run: %v", err)
		}
		return row, r, m, h, stepID, status
	}
	run := func(t *testing.T, mintErr error) (store.Run, *runRig, *failMinter, broker.Hooks, string, int) {
		return runAs(t, mintErr, stepEnding{res: stepbox.Result{ExitCode: 1}}) // the step's tool gave up on the 5xx
	}
	t.Run("the broker marks the connection signed out", func(t *testing.T) {
		row, r, m, h, stepID, status := run(t, broker.ErrSSOExpired)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("the broker answered the step's mint with %d; want 503 (sign-in lapsed)", status)
		}
		if row.State != store.StateFailed || row.Class != string(ClassAuth) {
			t.Fatalf("run %s/%s (%s); want failed/auth", row.State, row.Class, row.Reason)
		}
		collect := r.steps(row.ID)["collect"]
		if len(collect) != 1 || collect[0].Class != string(ClassAuth) || !strings.Contains(collect[0].Reason, `"main"`) || !strings.Contains(collect[0].Reason, "sign in") {
			t.Fatalf("collect rows %+v; want one failed/auth row naming the connection", collect)
		}
		if r.callsOf("collect") != 1 || m.n.Load() != 1 {
			t.Fatalf("collect ran %d times, minted %d times; want once each (no retry loop)", r.callsOf("collect"), m.n.Load())
		}
		if r.eg.liveCount() != 0 {
			t.Fatal("the egress principal outlived the step")
		}
		// The flag was read before the principal ended; ending it forgot it.
		if cs := h.AWSConnState(stepID); len(cs) != 0 {
			t.Fatalf("the broker still flags %v after the step", cs)
		}
	})
	// R19: a step CuliBox itself stopped is not a refused answer, so a
	// signed-out connection does not turn it into auth: the stop (Stopped),
	// and any failure while the run's context is cancelled.
	t.Run("a step CuliBox stopped stays a crash", func(t *testing.T) {
		row, r, _, _, _, _ := runAs(t, broker.ErrSSOExpired, stepEnding{
			res: stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true}})
		got := r.steps(row.ID)["collect"]
		if len(got) != 1 || got[0].Class != string(ClassCrash) || got[0].Reason != "CuliBox stopped the step" {
			t.Fatalf("collect rows %+v; want one crash row with the stop's reason", got)
		}
	})
	t.Run("a step that failed while the run was cancelled stays as it failed", func(t *testing.T) {
		row, r, _, _, _, _ := runAs(t, broker.ErrSSOExpired, stepEnding{
			res: stepbox.Result{ExitCode: -1, Fail: stepbox.FailTimeout, Reason: "the step ran past its time limit"}, cancel: true})
		got := r.steps(row.ID)["collect"]
		if len(got) != 1 || got[0].Class == string(ClassAuth) {
			t.Fatalf("collect rows %+v; want one row, not auth", got)
		}
	})
	t.Run("another mint failure stays a crash", func(t *testing.T) {
		row, r, _, _, _, _ := run(t, &broker.MintError{Code: "AccessDenied", Detail: "not allowed"})
		if row.State != store.StateFailed || row.Class != string(ClassCrash) {
			t.Fatalf("run %s/%s (%s); want failed/crash", row.State, row.Class, row.Reason)
		}
		if got := r.steps(row.ID)["collect"]; len(got) != 1 || got[0].Class != string(ClassCrash) {
			t.Fatalf("collect rows %+v", got)
		}
	})
}

func envValue(env []string, name string) (string, bool) {
	for _, kv := range env {
		if n, v, ok := strings.Cut(kv, "="); ok && n == name {
			return v, true
		}
	}
	return "", false
}

// The grant's own reader of a connection's sign-in judges an sso_direct
// connection the stricter way (SignInOfDirect), as every sso_direct mint does:
// its source profile must itself be an IAM Identity Center one. An assume_role
// connection over the same profile is judged by the session it signs in with.
func TestGrantSignInReadUsesTheDirectReadForSSODirect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(home, "none-credentials"))
	cfg := filepath.Join(home, "aws-config")
	text := "[profile dev]\nsso_session = corp\nsso_account_id = 111111111111\nsso_role_name = R\nregion = us-east-1\n" +
		"[sso-session corp]\nsso_start_url = https://corp.awsapps.com/start\nsso_region = us-east-1\n" +
		"[profile role]\nrole_arn = arn:aws:iam::123456789012:role/R\nsource_profile = dev\n"
	if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	// no token cache at all: signed out for any SSO profile ("never")
	sb := &serviceBroker{}
	role := config.AWSConnection{Name: "c", AWSBinding: config.AWSBinding{SourceProfile: "role"}}
	direct := role
	direct.Mode = config.AWSModeSSODirect
	var out *SignedOutError
	if err := sb.signedIn([]broker.StepConn{{Conn: role}}); !errors.As(err, &out) || out.Connection != "c" {
		t.Fatalf("assume_role over a signed-out SSO profile: %v; want SignedOutError", err)
	}
	if err := sb.signedIn([]broker.StepConn{{Conn: direct}}); err != nil {
		t.Fatalf("sso_direct on an assume-role profile: %v; want the direct read (not an SSO profile, left to the mint)", err)
	}
	pure := config.AWSConnection{Name: "d", AWSBinding: config.AWSBinding{SourceProfile: "dev", Mode: config.AWSModeSSODirect}}
	if err := sb.signedIn([]broker.StepConn{{Conn: pure}}); !errors.As(err, &out) || out.Connection != "d" {
		t.Fatalf("sso_direct on the SSO profile with no sign-in: %v; want SignedOutError", err)
	}
}

// Only a step that failed as the tool giving up (crash, timeout, a missing
// file) is turned into auth by a signed-out connection; a success, a budget
// stop and an unmet need keep their class, and nothing flagged changes nothing.
func TestSignedOutOutcomeOnlyRewritesToolFailures(t *testing.T) {
	flagged := []string{"main"}
	for _, c := range []Class{ClassCrash, ClassTimeout, ClassMissingFile} {
		if got := signedOutOutcome(Outcome{Class: c, Reason: "x"}, flagged); got.Class != ClassAuth || !strings.Contains(got.Reason, `"main"`) {
			t.Errorf("%s with a signed-out connection = %+v; want auth", c, got)
		}
		if got := signedOutOutcome(Outcome{Class: c, Reason: "x"}, nil); got.Class != c {
			t.Errorf("%s with nothing flagged = %+v; want unchanged", c, got)
		}
	}
	for _, c := range []Class{ClassOK, ClassBudgetHit, ClassNeedUnmet, ClassQuota, ClassCheckFailed, ClassDeniedTool} {
		if got := signedOutOutcome(Outcome{Class: c}, flagged); got.Class != c {
			t.Errorf("%s = %+v; want unchanged", c, got)
		}
	}
	if got := signedOutOutcome(Outcome{Class: ClassCrash}, []string{"a", "b"}); !strings.Contains(got.Reason, `"a", "b"`) {
		t.Errorf("reason %q should name both connections", got.Reason)
	}
}
