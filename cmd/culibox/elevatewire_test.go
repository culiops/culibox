package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/ssologin"
	"github.com/culiops/culibox/internal/web"
)

// noMinter stands in for the STS minter: it fails every mint locally, so no
// test here reads the host's AWS config or reaches AWS.
type noMinter struct{}

func (noMinter) Mint(context.Context, broker.MintInput) (broker.Creds, error) {
	return broker.Creds{}, errors.New("no minting in tests")
}

// testBroker is a broker over an empty session table, a minter that cannot
// mint, and a throwaway audit store.
func testBroker(t *testing.T) *broker.Broker {
	t.Helper()
	audit, err := broker.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = audit.Close() })
	return broker.New([]byte(strings.Repeat("s", 32)),
		func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, noMinter{}, audit)
}

type fakeRunner struct {
	key, profile string
	err          error
	done         ssologin.Done
	status       *ssologin.State
}

func (f *fakeRunner) Start(key, profile string, done ssologin.Done) (ssologin.State, error) {
	f.key, f.profile, f.done = key, profile, done
	return ssologin.State{State: "waiting", Code: "ABCD-EFGH"}, f.err
}

func (f *fakeRunner) Status(string) (ssologin.State, bool) {
	if f.status == nil {
		return ssologin.State{}, false
	}
	return *f.status, true
}

func boundSess(id string) *session.Session {
	b := &config.AWSBinding{SourceProfile: "sandbox-admin", RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent",
		Region: "ap-southeast-1", Elevate: &config.AWSElevate{RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent-write"}}
	return &session.Session{ID: id, Agent: "aws", Cwd: "/w/proj", Runtime: config.RuntimeBox, Box: "ab-box-1", AWS: b, Exclusive: true}
}

func TestSSOLoginUsesTheRecordedProfileOnly(t *testing.T) {
	r := &fakeRunner{}
	e := elevationService{brk: testBroker(t), runner: r, get: func(id string) (*session.Session, bool) { return boundSess(id), id == "aws-1" }}
	if _, err := e.SSOLogin("aws-1", ""); err != nil {
		t.Fatal(err)
	}
	if r.profile != "sandbox-admin" || r.key == "" {
		t.Fatalf("runner got %q/%q", r.key, r.profile)
	}
	if _, err := e.SSOLogin("nope", ""); !errors.Is(err, web.ErrElevationUnknown) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestSSOLoginWithoutTheCLIOffersTheCommand(t *testing.T) {
	e := elevationService{brk: testBroker(t), get: func(id string) (*session.Session, bool) { return boundSess(id), true }}
	_, err := e.SSOLogin("aws-1", "")
	var le *web.SSOLoginError
	if !errors.As(err, &le) || le.Command != "aws sso login --profile sandbox-admin" {
		t.Fatalf("got %v", err)
	}
}

func TestSSOLoginRunnerFailureOffersTheCommand(t *testing.T) {
	e := elevationService{brk: testBroker(t), runner: &fakeRunner{err: ssologin.ErrUnparsed},
		get: func(id string) (*session.Session, bool) { return boundSess(id), true }}
	_, err := e.SSOLogin("aws-1", "")
	var le *web.SSOLoginError
	if !errors.As(err, &le) || le.Command != "aws sso login --profile sandbox-admin" || !errors.Is(err, ssologin.ErrUnparsed) {
		t.Fatalf("got %v", err)
	}
}

// A plain Host session (HostBroker false: unbound, or started by an older
// release without node) still has no card; see
// TestElevationAppliesToAHostBrokerSession for one that does (#360).
func TestElevationOnlyAppliesToLiveBoxedBoundSessions(t *testing.T) {
	host := boundSess("h-1")
	host.Runtime = config.RuntimeHost
	unbound := boundSess("u-1")
	unbound.AWS = nil
	sessions := map[string]*session.Session{"h-1": host, "u-1": unbound}
	e := elevationService{brk: testBroker(t), get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok }}
	for _, id := range []string{"h-1", "u-1", "missing"} {
		if _, err := e.Grant(id, broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie}); !errors.Is(err, web.ErrElevationUnknown) {
			t.Errorf("Grant(%s): %v", id, err)
		}
		if _, err := e.Drop(id, broker.CredCookie); !errors.Is(err, web.ErrElevationUnknown) {
			t.Errorf("Drop(%s): %v", id, err)
		}
		if _, err := e.SSOLogin(id, ""); !errors.Is(err, web.ErrElevationUnknown) {
			t.Errorf("SSOLogin(%s): %v", id, err)
		}
		if _, ok := e.ssoStatus(id); ok {
			t.Errorf("ssoStatus(%s) answered for a session the card does not apply to", id)
		}
	}
}

// hostBrokerSess is a bound Host session whose bindings the broker serves
// (#360): no box, not exclusive.
func hostBrokerSess(id string) *session.Session {
	s := boundSess(id)
	s.Runtime, s.Box, s.Exclusive, s.HostBroker = config.RuntimeHost, "", false, true
	return s
}

// D8 (#360): a bound Host session served by the broker gets the same card as a
// box: grant, drop, sign-in and its status.
func TestElevationAppliesToAHostBrokerSession(t *testing.T) {
	r := &fakeRunner{status: &ssologin.State{State: "waiting", Code: "ABCD-EFGH"}}
	e := elevationService{brk: testBroker(t), runner: r,
		get: func(id string) (*session.Session, bool) { return hostBrokerSess(id), id == "hb-1" }}
	// The broker itself answers (it knows no session here), not the service.
	if _, err := e.Grant("hb-1", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie}); errors.Is(err, web.ErrElevationUnknown) || !errors.Is(err, broker.ErrElevateRefused) {
		t.Errorf("Grant: %v", err)
	}
	if _, err := e.Drop("hb-1", broker.CredCookie); err != nil {
		t.Errorf("Drop: %v", err)
	}
	if _, err := e.SSOLogin("hb-1", ""); err != nil || r.profile != "sandbox-admin" {
		t.Errorf("SSOLogin: %v (runner profile %q)", err, r.profile)
	}
	if st, ok := e.ssoStatus("hb-1"); !ok || st.Login == nil {
		t.Errorf("ssoStatus: %+v %v", st, ok)
	}
}

func TestDropWithNoWindowIsTheInactiveView(t *testing.T) {
	e := elevationService{brk: testBroker(t), get: func(id string) (*session.Session, bool) { return boundSess(id), true }}
	v, err := e.Drop("aws-1", broker.CredCookie)
	if err != nil || v.Active {
		t.Fatalf("got %+v, %v", v, err)
	}
}

// The grant's check is the box layer's ClaimForGrant (claim), not the panel's
// read-only GrantBlocker.
func TestClaimCheckUsesTheSessionsCwdAndBox(t *testing.T) {
	var got []string
	e := elevationService{get: func(id string) (*session.Session, bool) { return boundSess(id), true },
		blocker: func(context.Context, string, string) (box.GrantBlock, error) {
			t.Error("the grant must not use the panel's read-only check")
			return box.GrantBlock{}, nil
		},
		claim: func(_ context.Context, cwd, self string) (box.GrantBlock, error) {
			got = []string{cwd, self}
			return box.GrantBlock{Why: "another box (instance PROD) uses /w/proj"}, nil
		}}
	if err := e.claimCheck("aws-1"); err == nil || !strings.Contains(err.Error(), "instance PROD") {
		t.Fatalf("got %v", err)
	}
	if !slices.Equal(got, []string{"/w/proj", "ab-box-1"}) {
		t.Fatalf("claim args %v", got)
	}
	e.claim = func(context.Context, string, string) (box.GrantBlock, error) {
		return box.GrantBlock{}, errors.New("docker down")
	}
	err := e.claimCheck("aws-1")
	if err == nil {
		t.Fatal("a listing failure must refuse the grant")
	}
	if strings.Contains(err.Error(), "docker down") {
		t.Errorf("the refusal shown to the user carries the internal error: %v", err)
	}
	e.claim = func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, nil }
	if err := e.claimCheck("aws-1"); err != nil {
		t.Fatalf("nothing blocking: %v", err)
	}
	e.claim = nil
	if err := e.claimCheck("aws-1"); err == nil {
		t.Fatal("no box manager must refuse, not allow")
	}
}

// #325: a grant refused because another box of this instance uses the folder
// names the sessions in that box and says to end them first; the panel says
// the same before anyone clicks.
func TestGrantRefusalNamesTheSessionsInTheBlockingBox(t *testing.T) {
	sh, other, gone := boundSess("sh-1"), boundSess("sh-2"), boundSess("sh-3")
	sh.Box, other.Box, gone.Box = "ab-box-sh", "ab-box-sh", "ab-box-sh"
	sessions := map[string]*session.Session{"aws-1": boundSess("aws-1"), "sh-1": sh, "sh-2": other, "sh-3": gone}
	gb := box.GrantBlock{Box: "ab-box-sh", Why: "another box (instance TEST) uses /w/proj; stop the session in it first"}
	e := elevationService{get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		list: func() []session.Info {
			return []session.Info{{ID: "aws-1", Name: "deploy"}, {ID: "sh-1", Name: "sh:proj"}, {ID: "sh-2"}, {ID: "sh-3", Name: "old", Exited: true}}
		},
		blocker: func(context.Context, string, string) (box.GrantBlock, error) { return gb, nil },
		claim:   func(context.Context, string, string) (box.GrantBlock, error) { return gb, nil }}
	err := e.claimCheck("aws-1")
	if err == nil {
		t.Fatal("a box in the folder must refuse the grant")
	}
	msg := err.Error()
	for _, want := range []string{`session "sh:proj" (sh-1)`, "session sh-2", "end them first"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "sh-3") || strings.Contains(msg, "aws-1") {
		t.Fatalf("an exited session or the session itself named: %q", msg)
	}
	if gc := e.grantContext("aws-1"); gc.Blocked != msg {
		t.Fatalf("the panel must say what the grant says: %q", gc.Blocked)
	}
	// One session: "it".
	delete(sessions, "sh-2")
	if err := e.claimCheck("aws-1"); err == nil || !strings.Contains(err.Error(), `session "sh:proj" (sh-1) uses this folder in another box; end it first`) {
		t.Fatalf("one session: %v", err)
	}
	// A box whose sessions are not known here keeps the box layer's sentence.
	gb.Box = "ab-box-unknown"
	if err := e.claimCheck("aws-1"); err == nil || err.Error() != gb.Why {
		t.Fatalf("unknown box: %v", err)
	}
}

// The box layer's write-hold hook: the broker's answer, led by the session's
// name, and "" while the session holds nothing.
func TestWriteHoldNamesTheSession(t *testing.T) {
	audit, err := broker.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = audit.Close() })
	sv := broker.SessionView{Agent: "aws", Boxed: true, Live: true, Exclusive: true, AWS: boundSess("aws-1").AWS}
	// A grant needs a current guardrail (#392): a minter and a reader that pass the check.
	brk := broker.New([]byte(strings.Repeat("s", 32)), func(string) (broker.SessionView, bool) { return sv, true }, &guardMinter{}, audit)
	brk.SetPolicyReader(guardReader(t, false))
	named := boundSess("aws-1")
	named.SetName("deploy")
	// The hook runs under the box layer's opMu: one session lookup, never the
	// full list (which reads transcripts, cost and broker state).
	e := elevationService{brk: brk, get: func(id string) (*session.Session, bool) { return named, id == "aws-1" },
		list: func() []session.Info {
			t.Error("writeHold must not list every session")
			return nil
		},
		claim: func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, nil }}
	brk.SetClaimCheck(e.claimCheck)
	if why, _ := e.writeHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("no window: %q", why)
	}
	if _, err := brk.Elevate("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie}); err != nil {
		t.Fatal(err)
	}
	if why, _ := e.writeHold("aws-1", time.Time{}); !strings.HasPrefix(why, `session "deploy" (aws-1) has a write window open until `) {
		t.Fatalf("open window: %q", why)
	}
	brk.Drop("aws-1", broker.CredCookie)
	if why, _ := e.writeHold("aws-1", time.Time{}); why != "" {
		t.Fatalf("dropped, nothing issued: %q", why)
	}
	if why, _ := e.writeHold("gone-1", time.Now()); !strings.HasPrefix(why, "session gone-1 was running when CuliBox or its box VM restarted") {
		t.Fatalf("an adopted box of a session not listed: %q", why)
	}
	// An exclusive box reaped at boot has no known session (#333).
	if why, _ := e.writeHold("", time.Now()); !strings.HasPrefix(why, "a session was running when CuliBox or its box VM restarted") {
		t.Fatalf("a reaped box of an unknown session: %q", why)
	}
}

func TestGrantContextListsLiveHostSessions(t *testing.T) {
	e := elevationService{get: func(id string) (*session.Session, bool) { return boundSess(id), true },
		list: func() []session.Info {
			return []session.Info{{ID: "zsh-1", Name: "zsh", Runtime: "host"}, {ID: "old-1", Runtime: "host", Exited: true},
				{ID: "aws-1", Runtime: "box"}}
		},
		blocker: func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, nil }}
	gc := e.grantContext("aws-1")
	if len(gc.HostSessions) != 1 || gc.HostSessions[0].ID != "zsh-1" || gc.Blocked != "" {
		t.Fatalf("%+v", gc)
	}
}

// A Host session being elevated is not among the "other host sessions" that
// can reach its credentials (#360).
func TestGrantContextLeavesOutTheElevatedHostSession(t *testing.T) {
	e := elevationService{get: func(id string) (*session.Session, bool) { return hostBrokerSess(id), true },
		list: func() []session.Info {
			return []session.Info{{ID: "zsh-1", Name: "zsh", Runtime: "host"}, {ID: "hb-1", Name: "me", Runtime: "host"}}
		},
		blocker: func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, nil }}
	gc := e.grantContext("hb-1")
	if len(gc.HostSessions) != 1 || gc.HostSessions[0].ID != "zsh-1" || gc.Blocked != "" {
		t.Fatalf("%+v", gc)
	}
}

// hostBroker is a broker whose lookup knows the given Host views.
func hostBroker(t *testing.T, views map[string]broker.SessionView) *broker.Broker {
	t.Helper()
	audit, err := broker.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = audit.Close() })
	// A grant needs a current guardrail (#392): a minter and a reader that pass the check.
	b := broker.New([]byte(strings.Repeat("s", 32)),
		func(id string) (broker.SessionView, bool) { v, ok := views[id]; return v, ok }, &guardMinter{}, audit)
	b.SetPolicyReader(guardReader(t, false))
	b.SetClaimCheck(func(string) error { return nil }) // no box uses the folder
	return b
}

// Fix round 1 (#360): a Host session's write window closes its folder to
// boxes. The grant records the session's folder; the box layer's hook lists
// it while the broker holds the session, and forgets it once the session has
// ended and holds nothing. A plain Host session is never listed.
func TestHostHoldsListTheGrantedHostSession(t *testing.T) {
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	hb := hostBrokerSess("hb-1")
	hb.Cwd = dir
	plain := hostBrokerSess("h-1")
	plain.HostBroker = false
	view := broker.SessionView{Agent: "aws", Host: true, Live: true, AWS: hb.AWS}
	brk := hostBroker(t, map[string]broker.SessionView{"hb-1": view, "h-1": view})
	sessions := map[string]*session.Session{"hb-1": hb, "h-1": plain}
	var mu sync.Mutex
	get := func(id string) (*session.Session, bool) {
		mu.Lock()
		defer mu.Unlock()
		s, ok := sessions[id]
		return s, ok
	}
	e := elevationService{brk: brk, get: get, hosts: newHostFolders()}

	if got := e.hostHolds(); len(got) != 0 {
		t.Fatalf("before any grant: %+v", got)
	}
	if _, err := e.Grant("h-1", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie}); !errors.Is(err, web.ErrElevationUnknown) {
		t.Fatalf("plain host grant: %v", err)
	}
	if _, err := e.Grant("hb-1", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie}); err != nil {
		t.Fatal(err)
	}
	got := e.hostHolds()
	if len(got) != 1 || got[0].Workspace != real || got[0].Ended ||
		!strings.HasPrefix(got[0].Why, "session hb-1 has a write window open until ") {
		t.Fatalf("after the grant: %+v", got)
	}
	// Dropped with nothing issued: no hold, but the live session stays known.
	if _, err := e.Drop("hb-1", broker.CredCookie); err != nil {
		t.Fatal(err)
	}
	if got := e.hostHolds(); len(got) != 0 {
		t.Fatalf("after the drop: %+v", got)
	}
	if n := len(e.hosts.snapshot()); n != 1 {
		t.Fatalf("a live session was forgotten: %d", n)
	}
	// Ended and holding nothing: forgotten.
	mu.Lock()
	delete(sessions, "hb-1")
	mu.Unlock()
	e.hostHolds()
	if n := len(e.hosts.snapshot()); n != 0 {
		t.Fatalf("an ended session with no hold is still listed: %d", n)
	}
}

// A Host session reattached at boot may hold write credentials the broker no
// longer knows about: it holds its folder as an adopted box does (#333).
func TestHostHoldsSeededAtBoot(t *testing.T) {
	hb := hostBrokerSess("hb-1")
	plain := hostBrokerSess("h-1")
	plain.HostBroker = false
	box1 := boundSess("b-1")
	sessions := map[string]*session.Session{"hb-1": hb, "h-1": plain, "b-1": box1}
	brk := hostBroker(t, nil)
	e := elevationService{brk: brk, get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		list:  func() []session.Info { return []session.Info{{ID: "hb-1"}, {ID: "h-1"}, {ID: "b-1"}} },
		hosts: newHostFolders()}
	e.seedHostFolders(time.Now())
	got := e.hostHolds()
	if len(got) != 1 || got[0].Workspace != "/w/proj" || !strings.Contains(got[0].Why, "restarted") {
		t.Fatalf("seeded holds: %+v", got)
	}
}

// F1 (#360): with Docker (or the Mac's VM) confirmed not running no box can be
// running, so none uses a Host session's folder: its grant goes ahead. A box
// session is refused as before, and any other listing failure refuses both.
// With Docker up a box over the folder still blocks the Host grant (#325).
func TestHostGrantWithTheBoxLayerDown(t *testing.T) {
	down := fmt.Errorf("box: listing boxes: %w", fmt.Errorf("%w: docker ps: Cannot connect to the Docker daemon", box.ErrDockerNotRunning))
	other := errors.New("box: listing boxes: docker ps: daemon is restarting")
	for _, tc := range []struct {
		name string
		sess *session.Session
		err  error
		ok   bool
	}{
		{"host, daemon down", hostBrokerSess("s-1"), down, true},
		{"box, daemon down", boundSess("s-1"), down, false},
		{"host, other error", hostBrokerSess("s-1"), other, false},
		{"plain host, daemon down", func() *session.Session { s := hostBrokerSess("s-1"); s.HostBroker = false; return s }(), down, false},
	} {
		check := func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, tc.err }
		e := elevationService{get: func(string) (*session.Session, bool) { return tc.sess, true }, claim: check, blocker: check}
		err := e.claimCheck("s-1")
		if tc.ok && err != nil {
			t.Errorf("%s: claimCheck %v", tc.name, err)
		}
		if !tc.ok && !errors.Is(err, errClaimUnchecked) {
			t.Errorf("%s: claimCheck %v, want %v", tc.name, err, errClaimUnchecked)
		}
		if tc.sess.HostBroker || tc.sess.Runtime == config.RuntimeBox { // grantContext needs a session with a card
			gc := e.grantContext("s-1")
			if want := map[bool]string{true: "", false: errClaimUnchecked.Error()}[tc.ok]; gc.Blocked != want {
				t.Errorf("%s: panel blocked %q, want %q", tc.name, gc.Blocked, want)
			}
		}
	}
	// Docker up: a box over the folder blocks the Host grant, as for a box.
	e := elevationService{get: func(string) (*session.Session, bool) { return hostBrokerSess("s-1"), true },
		claim: func(context.Context, string, string) (box.GrantBlock, error) {
			return box.GrantBlock{Box: "ab-box-9", Why: "another box (instance PROD) uses /w/proj; stop the session in it first"}, nil
		}}
	if err := e.claimCheck("s-1"); err == nil || !strings.Contains(err.Error(), "another box (instance PROD) uses /w/proj") {
		t.Fatalf("docker up, shared folder: %v", err)
	}
}

func TestGrantContextReportsABlockerAndALookupFailure(t *testing.T) {
	e := elevationService{get: func(id string) (*session.Session, bool) { return boundSess(id), true },
		blocker: func(context.Context, string, string) (box.GrantBlock, error) {
			return box.GrantBlock{Why: "another box uses /w/proj"}, nil
		}}
	if gc := e.grantContext("aws-1"); gc.Blocked != "another box uses /w/proj" || gc.HostSessions == nil {
		t.Fatalf("%+v", gc)
	}
	e.blocker = func(context.Context, string, string) (box.GrantBlock, error) {
		return box.GrantBlock{}, errors.New("docker down")
	}
	if gc := e.grantContext("aws-1"); gc.Blocked != "could not check this folder's boxes; try again" {
		t.Fatalf("%+v", gc)
	}
}

func TestSSOStatusReportsTheFlowAndTheCommand(t *testing.T) {
	r := &fakeRunner{}
	e := elevationService{brk: testBroker(t), runner: r, get: func(id string) (*session.Session, bool) { return boundSess(id), true }}
	if _, ok := e.ssoStatus("aws-1"); ok {
		t.Fatal("nothing expired and no flow: no sso object")
	}
	r.status = &ssologin.State{State: "waiting", Code: "ABCD-EFGH"}
	st, ok := e.ssoStatus("aws-1")
	if !ok || st.Login == nil || st.Login.Code != "ABCD-EFGH" || st.Command != "aws sso login --profile sandbox-admin" || st.Expired {
		t.Fatalf("%+v %v", st, ok)
	}
}

// An exited session that is still listed: no new grant, no sign-in, but Drop
// still lowers power (the overlay outlives the session until it expires).
func TestDropWorksForAnExitedSessionButNothingElseDoes(t *testing.T) {
	sess := boundSess("aws-1")
	exited := true
	e := elevationService{brk: testBroker(t), get: func(string) (*session.Session, bool) { return sess, true },
		exited: func(*session.Session) bool { return exited }}
	if _, err := e.Drop("aws-1", broker.CredCookie); err != nil {
		t.Fatalf("Drop of an exited session: %v", err)
	}
	if _, err := e.Grant("aws-1", broker.ElevateRequest{Minutes: 30, Reason: "x", Cred: broker.CredCookie}); !errors.Is(err, web.ErrElevationUnknown) {
		t.Errorf("Grant of an exited session: %v", err)
	}
	if _, err := e.SSOLogin("aws-1", ""); !errors.Is(err, web.ErrElevationUnknown) {
		t.Errorf("SSOLogin of an exited session: %v", err)
	}
	host := boundSess("h-1")
	host.Runtime = config.RuntimeHost
	e.get = func(string) (*session.Session, bool) { return host, true }
	if _, err := e.Drop("h-1", broker.CredCookie); !errors.Is(err, web.ErrElevationUnknown) {
		t.Errorf("Drop on a host-tier session: %v", err)
	}
}

// The command a human pastes into a shell is built only from a name the sign-in
// accepts: a sidecar-restored binding is not re-validated at load.
func TestSignInCommandOnlyForAValidProfile(t *testing.T) {
	bad := boundSess("aws-1")
	bad.AWS.SourceProfile = "x; rm -rf ~"
	r := &fakeRunner{status: &ssologin.State{State: "waiting", Code: "ABCD-EFGH"}}
	e := elevationService{brk: testBroker(t), runner: r, get: func(string) (*session.Session, bool) { return bad, true }}
	_, err := e.SSOLogin("aws-1", "")
	var le *web.SSOLoginError
	if !errors.As(err, &le) || le.Command != "" {
		t.Fatalf("an invalid profile must carry no command: %v", err)
	}
	if r.profile != "" {
		t.Errorf("the runner was started with %q", r.profile)
	}
	e.runner = nil
	if _, err := e.SSOLogin("aws-1", ""); !errors.As(err, &le) || le.Command != "" {
		t.Fatalf("no CLI and an invalid profile: %v", err)
	}
	e.runner = r
	if st, ok := e.ssoStatus("aws-1"); ok && st.Command != "" {
		t.Errorf("status carries %q for an invalid profile", st.Command)
	}
}

// GET .../aws polls grantContext every 3 s during a sign-in: it must not list
// boxes for a session nothing can be granted on.
func TestGrantContextSkipsTheBoxListingWhereNothingCanBeGranted(t *testing.T) {
	calls := 0
	blocker := func(context.Context, string, string) (box.GrantBlock, error) { calls++; return box.GrantBlock{}, nil }
	exitedSess, noElev, host := boundSess("e-1"), boundSess("n-1"), boundSess("h-1")
	noElev.AWS.Elevate = nil
	host.Runtime = config.RuntimeHost
	sessions := map[string]*session.Session{"e-1": exitedSess, "n-1": noElev, "h-1": host, "ok": boundSess("ok")}
	e := elevationService{get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		blocker: blocker, exited: func(s *session.Session) bool { return s == exitedSess }}
	for _, id := range []string{"e-1", "n-1", "h-1", "missing"} {
		if gc := e.grantContext(id); calls != 0 || gc.HostSessions == nil || gc.Blocked != "" {
			t.Fatalf("%s: listed boxes (%d calls) or returned %+v", id, calls, gc)
		}
	}
	e.grantContext("ok")
	if calls != 1 {
		t.Fatalf("a live elevatable session must be checked once, got %d", calls)
	}
}

func connSess(id string) *session.Session {
	c := boundSess(id)
	a := config.AWSConnection{Name: "a", AWSBinding: *c.AWS}
	a.SourceProfile = "prof-a"
	b := config.AWSConnection{Name: "b", AWSBinding: *c.AWS}
	b.SourceProfile, b.Elevate = "prof-b", nil
	c.AWSConns = []config.AWSConnection{a, b}
	c.AWS = nil
	return c
}

// Sign-in by name resolves source_profile from the session's RECORDED
// connection, never from the request; a missing or unbound name is refused
// before any process starts.
func TestSSOLoginByNameUsesRecordedProfile(t *testing.T) {
	r := &fakeRunner{}
	sessions := map[string]*session.Session{"c-1": connSess("c-1"), "aws-1": boundSess("aws-1")}
	e := elevationService{brk: testBroker(t), runner: r, get: func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok }}
	if _, err := e.SSOLogin("c-1", "b"); err != nil || r.profile != "prof-b" || r.key != "prof-b" {
		t.Fatalf("b: %v runner %q/%q", err, r.key, r.profile)
	}
	if _, err := e.SSOLogin("c-1", "a"); err != nil || r.profile != "prof-a" {
		t.Fatalf("a: %v runner %q", err, r.profile)
	}
	r.profile = ""
	for _, c := range []struct{ id, name string }{{"c-1", ""}, {"c-1", "zzz"}, {"c-1", "Bad Name!"}, {"aws-1", "a"}} {
		_, err := e.SSOLogin(c.id, c.name)
		if !errors.Is(err, web.ErrConnectionName) || r.profile != "" {
			t.Errorf("%s/%q: %v (runner %q)", c.id, c.name, err, r.profile)
		}
	}
	// The completion is audited against that connection.
	r.done(true, "")
}

// A session bound by named connections is elevatable and signs in per
// connection: grant and drop reach the broker, the status and grant panel
// answer for it.
func TestConnectionBoundSessionElevatesPerConnection(t *testing.T) {
	c := connSess("c-1")
	r := &fakeRunner{}
	calls := 0
	e := elevationService{brk: testBroker(t), runner: r, get: func(id string) (*session.Session, bool) { return c, id == "c-1" },
		blocker: func(context.Context, string, string) (box.GrantBlock, error) { calls++; return box.GrantBlock{}, nil }}
	if _, ok := e.bound("c-1"); !ok {
		t.Fatal("a connection-bound live boxed session must count as bound")
	}
	if _, ok := e.ssoStatus("c-1"); ok {
		t.Error("nothing expired and no flow: no sso object")
	}
	r.status = &ssologin.State{State: "waiting", Code: "ABCD-EFGH"}
	st, ok := e.ssoStatus("c-1")
	if !ok || len(st.Sources) != 2 {
		t.Fatalf("one entry per source: %+v %v", st, ok)
	}
	if s0 := st.Sources[0]; s0.Source != "prof-a" || !slices.Equal(s0.Names, []string{"a"}) || s0.Command != "aws sso login --profile prof-a" ||
		s0.Login == nil || s0.Expired {
		t.Fatalf("source a: %+v", s0)
	}
	gc := e.grantContext("c-1")
	if calls != 1 || gc.HostSessions == nil || gc.Blocked != "" {
		t.Fatalf("a session with a write-capable connection fills the panel: %+v (%d calls)", gc, calls)
	}
	if _, err := e.Drop("c-1", broker.CredCookie); err != nil {
		t.Errorf("Drop: %v", err)
	}
}

// The grant panel carries the last guardrail check of each write role, keyed by
// connection name ("" for a legacy binding). A role never checked reads
// unverified / not_checked (a restart empties the broker's cache, and the panel
// must not then look like "attached"); a connection without an elevate role has
// no key.
func TestGrantContextCarriesTheGuardrailStatePerConnection(t *testing.T) {
	brk := testBroker(t) // no policy reader: a check records "unverified"
	get := func(id string) (*session.Session, bool) {
		if id == "c-1" {
			return connSess("c-1"), true
		}
		return boundSess(id), true
	}
	e := elevationService{brk: brk, get: get,
		blocker: func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, nil }}
	if gc := e.grantContext("c-1"); !maps.Equal(gc.Guardrail, map[string]string{"a": "unverified"}) ||
		!maps.Equal(gc.GuardrailReason, map[string]string{"a": "not_checked"}) {
		t.Fatalf("nothing checked yet reads not checked (b has no elevate role): %v %v", gc.Guardrail, gc.GuardrailReason)
	}
	if gc := e.grantContext("aws-1"); !maps.Equal(gc.Guardrail, map[string]string{"": "unverified"}) ||
		!maps.Equal(gc.GuardrailReason, map[string]string{"": "not_checked"}) {
		t.Fatalf("legacy, nothing checked yet reads not checked: %v %v", gc.Guardrail, gc.GuardrailReason)
	}
	c := connSess("c-1")
	brk.ProbeBase("c-1", "aws", config.Bindings{AWSConns: c.AWSConns})
	if gc := e.grantContext("c-1"); !maps.Equal(gc.Guardrail, map[string]string{"a": "unverified"}) {
		t.Fatalf("connection a only (b has no elevate role): %v", gc.Guardrail)
	} else if !maps.Equal(gc.GuardrailReason, map[string]string{"a": "probe_disabled"}) {
		t.Fatalf("an unverified state carries its reason: %v", gc.GuardrailReason)
	}
	l := boundSess("aws-1")
	brk.ProbeBase("aws-1", "aws", config.Bindings{AWS: l.AWS})
	if gc := e.grantContext("aws-1"); !maps.Equal(gc.Guardrail, map[string]string{"": "unverified"}) {
		t.Fatalf("legacy binding is key \"\": %v", gc.Guardrail)
	} else if !maps.Equal(gc.GuardrailReason, map[string]string{"": "probe_disabled"}) {
		t.Fatalf("legacy reason: %v", gc.GuardrailReason)
	}
	// No broker (a test wiring): no panic, no state.
	if gc := (elevationService{get: get}).grantContext("aws-1"); gc.Guardrail != nil {
		t.Fatalf("%v", gc.Guardrail)
	}
}

func TestSignInByConnReadsTheRecordedProfiles(t *testing.T) {
	var asked []string
	s := boundSess("aws-1")
	s.AWS = nil
	conn := func(name, prof, mode string) config.AWSConnection {
		return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: prof, Mode: mode}}
	}
	s.AWSConns = []config.AWSConnection{conn("a", "corp", ""), conn("b", "corp", ""), conn("d", "corp", config.AWSModeSSODirect), conn("bad", "-x", "")}
	until := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	e := elevationService{get: func(id string) (*session.Session, bool) { return s, id == "aws-1" },
		signIn: func(_ context.Context, p string, direct bool, _ time.Time) broker.SignIn {
			asked = append(asked, fmt.Sprintf("%s/%v", p, direct))
			return broker.SignIn{State: broker.SignedIn, Until: until}
		}}
	got := e.signInByConn("aws-1")
	if len(got) != 3 || got["a"].Until != until || got["b"].Until != until || got["d"].State != broker.SignedIn {
		t.Fatalf("got %v", got)
	}
	if _, ok := got["bad"]; ok {
		t.Fatal("an invalid recorded profile name is never read")
	}
	if !slices.Equal(asked, []string{"corp/false", "corp/true"}) {
		t.Fatalf("reads %v, want one per (profile, direct)", asked)
	}
	if e.signInByConn("other") != nil {
		t.Fatal("an unknown session id gets nothing")
	}
}

func TestSignInByConnIsNilForExitedOrLegacySessions(t *testing.T) {
	fail := func(context.Context, string, bool, time.Time) broker.SignIn {
		t.Fatal("no read")
		return broker.SignIn{}
	}
	legacy := boundSess("aws-1") // the legacy inline binding
	e := elevationService{get: func(string) (*session.Session, bool) { return legacy, true }, signIn: fail}
	if e.signInByConn("aws-1") != nil {
		t.Fatal("legacy: nil")
	}
	// A named-connection session is read while live and nil once it has exited:
	// the exit test is what stops the read, so the session must otherwise qualify.
	named := boundSess("aws-1")
	named.AWS = nil
	named.AWSConns = []config.AWSConnection{{Name: "a", AWSBinding: config.AWSBinding{SourceProfile: "corp"}}}
	e = elevationService{get: func(string) (*session.Session, bool) { return named, true }, signIn: fail,
		exited: func(*session.Session) bool { return true }}
	if e.signInByConn("aws-1") != nil {
		t.Fatal("exited: nil")
	}
	e.exited = func(*session.Session) bool { return false }
	e.signIn = func(context.Context, string, bool, time.Time) broker.SignIn {
		return broker.SignIn{State: broker.SignInExpired}
	}
	if got := e.signInByConn("aws-1"); len(got) != 1 || got["a"].State != broker.SignInExpired {
		t.Fatalf("live named session: %v", got)
	}
}

// guardMinter hands out fake credentials for the guardrail check's read-role
// mint and counts them (no AWS, no network).
type guardMinter struct {
	mu    sync.Mutex
	roles []string
}

func (m *guardMinter) Mint(_ context.Context, in broker.MintInput) (broker.Creds, error) {
	m.mu.Lock()
	m.roles = append(m.roles, in.RoleARN)
	m.mu.Unlock()
	return broker.Creds{AccessKeyID: "ASIAFAKE", SecretAccessKey: "s", SessionToken: "t", Expiration: time.Now().Add(time.Hour)}, nil
}

type guardDocs []string

func (d guardDocs) RolePolicies(context.Context, string) ([]awsprobe.RolePolicy, error) {
	var out []awsprobe.RolePolicy
	for _, doc := range d {
		out = append(out, awsprobe.RolePolicy{Doc: doc})
	}
	return out, nil
}

func (d guardDocs) ManagedPolicyDoc(context.Context, string) (string, error) {
	return "", errors.New("not used")
}

// guardBroker is a broker whose guardrail check reads docs from a fake IAM:
// the full deny set and the irreversible class for attached, minus one #331
// entry for missing.
func guardBroker(t *testing.T, missing bool) (*broker.Broker, *guardMinter) {
	t.Helper()
	audit, err := broker.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = audit.Close() })
	m := &guardMinter{}
	b := broker.New([]byte(strings.Repeat("s", 32)),
		func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, m, audit)
	b.SetPolicyReader(guardReader(t, missing))
	return b, m
}

// guardReader is a policy reader over a fake IAM that holds the full deny set
// and the irreversible class, minus one #331 entry when missing.
func guardReader(t *testing.T, missing bool) broker.PolicyReader {
	t.Helper()
	denies := awsscope.GuardrailDenies()
	if missing {
		denies = denies[1:]
	}
	denies = append(slices.Clone(denies), awsscope.IrreversibleDenies()...)
	doc, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{
		map[string]any{"Effect": "Deny", "Action": denies, "Resource": "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	return func(context.Context, aws.Credentials, string, string) (broker.PolicyDocsAPI, error) {
		return guardDocs{string(doc)}, nil
	}
}

// A restart empties the broker's in-memory guardrail cache. A session that
// survived it must not read as "attached" (or as nothing): every write-capable
// binding with no cached result reads unverified / not_checked, the legacy
// binding and a named connection alike; a cached result still reads as itself;
// a binding that cannot be granted (sso_direct) stays out.
func TestGuardrailStatesAfterARestartReadNotCheckedNeverAttached(t *testing.T) {
	get := func(id string) (*session.Session, bool) {
		if id == "c-1" {
			return connSess("c-1"), true
		}
		return boundSess(id), true
	}
	block := func(context.Context, string, string) (box.GrantBlock, error) { return box.GrantBlock{}, nil }
	for _, missing := range []bool{false, true} {
		brk, _ := guardBroker(t, missing) // fresh = just restarted: nothing cached
		e := elevationService{brk: brk, get: get, blocker: block}
		gc := e.grantContext("aws-1")
		if gc.Guardrail[""] != "unverified" || gc.GuardrailReason[""] != "not_checked" {
			t.Fatalf("missing=%v restarted, legacy: %v %v", missing, gc.Guardrail, gc.GuardrailReason)
		}
		gc = e.grantContext("c-1")
		if gc.Guardrail["a"] != "unverified" || gc.GuardrailReason["a"] != "not_checked" {
			t.Fatalf("missing=%v restarted, connection: %v %v", missing, gc.Guardrail, gc.GuardrailReason)
		}
		if _, ok := gc.Guardrail["b"]; ok {
			t.Fatalf("b has no elevate role: %v", gc.Guardrail)
		}
		// A cached result reads as itself, with no reason unless unverified.
		l := boundSess("aws-1")
		brk.KickGuardrail("aws-1", "aws", config.Bindings{AWS: l.AWS})
		brk.StopProbes(5 * time.Second)
		want := "attached"
		if missing {
			want = "missing"
		}
		gc = e.grantContext("aws-1")
		if gc.Guardrail[""] != want || len(gc.GuardrailReason) != 0 {
			t.Fatalf("missing=%v after the check: %v %v, want %s", missing, gc.Guardrail, gc.GuardrailReason, want)
		}
	}
	// sso_direct cannot be granted: no panel line, as before.
	s := boundSess("d-1")
	s.AWS.Mode = config.AWSModeSSODirect
	e := elevationService{brk: testBroker(t), get: func(string) (*session.Session, bool) { return s, true }, blocker: block}
	if gc := e.grantContext("d-1"); len(gc.Guardrail) != 0 {
		t.Fatalf("sso_direct: %v", gc.Guardrail)
	}
}

// seedGuardrails checks, at boot, every live elevatable broker-served session
// (boxed and Host), and no other: not an exited one, not one without an elevate
// role, not a Host session the broker does not serve.
func TestSeedGuardrailsChecksOnlyLiveElevatableSessions(t *testing.T) {
	brk, m := guardBroker(t, false)
	mk := func(id string) *session.Session {
		s := boundSess(id)
		s.AWS.RoleARN = "arn:aws:iam::123456789012:role/agentbox-" + id
		s.AWS.Elevate = &config.AWSElevate{RoleARN: "arn:aws:iam::123456789012:role/agentbox-" + id + "-write"}
		return s
	}
	sessions := map[string]*session.Session{
		"boxed": mk("boxed"), "hosted": mk("hosted"), "gone": mk("gone"), "plain": mk("plain"), "unserved": mk("unserved"),
	}
	sessions["hosted"].Runtime, sessions["hosted"].Box, sessions["hosted"].HostBroker = config.RuntimeHost, "", true
	sessions["unserved"].Runtime, sessions["unserved"].Box = config.RuntimeHost, ""
	sessions["plain"].AWS.Elevate = nil
	var infos []session.Info
	for id := range sessions {
		infos = append(infos, session.Info{ID: id})
	}
	e := elevationService{brk: brk, list: func() []session.Info { return infos },
		get:    func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		exited: func(s *session.Session) bool { return s == sessions["gone"] }}
	e.seedGuardrails()
	brk.StopProbes(5 * time.Second) // waits for the background checks
	for id, want := range map[string]bool{"boxed": true, "hosted": true, "gone": false, "plain": false, "unserved": false} {
		got := brk.GuardrailOf(*sessions[id].AWS)
		if checked := got.Reason != awsprobe.ReasonNotChecked; checked != want {
			t.Errorf("%s: checked=%v want %v (%+v)", id, checked, want, got)
		}
		if want && got.State != awsprobe.GuardrailAttached {
			t.Errorf("%s: %+v", id, got)
		}
	}
	if len(m.roles) != 2 {
		t.Errorf("mints %v, want one read-role mint per checked session", m.roles)
	}
	// Nil wiring never panics.
	(elevationService{}).seedGuardrails()
	(elevationService{brk: brk}).seedGuardrails()
}
