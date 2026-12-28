package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/permission"
)

// An app code step that reads GitHub: /v1/github/token gives it a token for the
// repositories and permissions of its grant and nothing else, while its approval
// says yes, and every token is revoked when the step ends.

// stepGH is a GitHub App a test can script. mint is asked before the fake gives a
// token, repos is the App's own list.
type stepGH struct {
	*fakeGH
	mint  func(ctx context.Context, in ghapp.MintInput) error
	repos func(ctx context.Context) (ghapp.RepoList, error)
	lists atomic.Int32
}

func (g *stepGH) Mint(ctx context.Context, in ghapp.MintInput) (ghapp.Minted, error) {
	if g.mint != nil {
		if err := g.mint(ctx, in); err != nil {
			g.fakeGH.mu.Lock()
			g.calls = append(g.calls, in)
			g.fakeGH.mu.Unlock()
			return ghapp.Minted{}, err
		}
	}
	return g.fakeGH.Mint(ctx, in)
}

func (g *stepGH) Repos(ctx context.Context, app, owner string) (ghapp.RepoList, error) {
	g.lists.Add(1)
	if app != "main" || !strings.EqualFold(owner, "acme") {
		return ghapp.RepoList{}, fmt.Errorf("listed %s %s", app, owner)
	}
	if g.repos == nil {
		return ghapp.RepoList{}, errors.New("no list in this test")
	}
	return g.repos(ctx)
}

func (g *stepGH) call(i int) ghapp.MintInput {
	g.fakeGH.mu.Lock()
	defer g.fakeGH.mu.Unlock()
	return g.calls[i]
}

// minted is every token the fake gave.
func (g *stepGH) minted() (all []string) {
	g.fakeGH.mu.Lock()
	defer g.fakeGH.mu.Unlock()
	for i := range g.n {
		all = append(all, fmt.Sprintf("ghs_FAKETOKEN%02d", i+1))
	}
	return all
}

// credRows records the events of the credential trail.
type credRows struct {
	mu   sync.Mutex
	rows []CredEvent
	err  error
	on   func()
}

func (c *credRows) RecordCred(e CredEvent) error {
	if c.on != nil {
		c.on()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.rows = append(c.rows, e)
	return nil
}

func acmeGrant() StepGitHub {
	return StepGitHub{Owner: "Acme", App: "main", ClientID: "Iv1.abc", Repos: []string{"shop-web", "Shop-API", "old-tool"},
		Permissions: map[string]string{"contents": "read", "vulnerability_alerts": "read"}}
}

func otherGrant() StepGitHub {
	return StepGitHub{Owner: "other", App: "second", ClientID: "Iv1.def", Repos: []string{"docs-site"},
		Permissions: map[string]string{"metadata": "read"}}
}

func ghGrant(owners ...StepGitHub) StepGrant {
	g := stepGrant()
	g.GitHub = owners
	return g
}

// nextGrant is a step that starts after the one of stepGrant.
func nextGrant() StepGrant {
	g := ghGrant(acmeGrant())
	g.ID, g.Box = "step-ffffffffffffffff", "ab-step-ffffffffffffffff"
	return g
}

// ghStep is a broker with one live step that reads GitHub.
type ghStep struct {
	t     *testing.T
	b     *Broker
	gh    *stepGH
	rec   *memRec
	creds *credRows
	now   *time.Time
	ap    *fakeApprovals
	tok   string
}

func ghStepOf(t *testing.T, g StepGrant, sessions map[string]SessionView) *ghStep {
	t.Helper()
	b, fg, rec, now := ghSetup(t, sessions)
	s := &ghStep{t: t, b: b, gh: &stepGH{fakeGH: fg}, rec: rec, creds: &credRows{}, now: now, ap: &fakeApprovals{}}
	b.SetGitHub(s.gh)
	b.SetApprovals(s.ap)
	b.credRec = s.creds
	s.tok = addStep(t, b, g)
	return s
}

func newGHStep(t *testing.T) *ghStep { return ghStepOf(t, ghGrant(acmeGrant(), otherGrant()), nil) }

func (s *ghStep) ask(body string) *httptest.ResponseRecorder {
	return callFrom(s.b, "/v1/github/token", stepBox, s.tok, body)
}

const acmeBody = `{"owner":"acme"}`

type stepGHReply struct {
	Token       string            `json:"token"`
	ExpiresAt   string            `json:"expires_at"`
	Permissions map[string]string `json:"permissions"`
	Missing     []string          `json:"missing"`
}

// token asks for acme's token and fails unless it gets one.
func (s *ghStep) token(body string) stepGHReply {
	s.t.Helper()
	w := s.ask(body)
	var out stepGHReply
	decode(s.t, w, &out)
	if w.Code != 200 || out.Token == "" {
		s.t.Fatalf("status %d: %s; want a token", w.Code, w.Body)
	}
	return out
}

// noGitHub fails unless w is the one static refusal.
func noGitHub(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body map[string]string
	decode(t, w, &body)
	if w.Code != http.StatusForbidden || len(body) != 1 || body["error"] != stepNoGitHubReply {
		t.Fatalf("status %d body %s; want 403 with the static refusal only", w.Code, w.Body)
	}
}

// says makes the approval answer every check with err from now on.
func (s *ghStep) says(err error) {
	s.ap.mu.Lock()
	defer s.ap.mu.Unlock()
	s.ap.refuse = func(int) error { return err }
}

// nothingLeft fails unless every token the fake gave was revoked, once, and
// nothing of the step is held.
func (s *ghStep) nothingLeft() {
	s.t.Helper()
	s.b.revokeWG.Wait()
	minted, revoked := s.gh.minted(), s.gh.revokedList()
	slices.Sort(revoked)
	if len(minted) == 0 || !slices.Equal(minted, revoked) {
		s.t.Fatalf("minted %v, revoked %v", minted, revoked)
	}
	s.held(0)
}

func (s *ghStep) held(n int) {
	s.t.Helper()
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	if len(s.b.ghIssued[stepID]) != n || (n == 0 && len(s.b.ghCache) != 0) || len(s.b.ghFlight) != 0 {
		s.t.Fatalf("listed %d, cached %d, in flight %d; want %d listed", len(s.b.ghIssued[stepID]), len(s.b.ghCache), len(s.b.ghFlight), n)
	}
}

func outcomes(rows []Row) (out []Outcome) {
	for _, r := range rows {
		out = append(out, r.Outcome)
	}
	return out
}

// noTokenIn fails when a row or an event has the text of a token.
func (s *ghStep) noTokenIn() {
	s.t.Helper()
	b, err := json.Marshal(struct {
		R []Row
		C []CredEvent
	}{s.rec.snapshot(), s.creds.rows})
	if err != nil || strings.Contains(string(b), "ghs_") || strings.Contains(string(b), s.tok) {
		s.t.Fatalf("a token in the audit: %s (%v)", b, err)
	}
}

func TestStepGitHubToken(t *testing.T) {
	s := newGHStep(t)
	var left time.Duration
	s.gh.mint = func(ctx context.Context, _ ghapp.MintInput) error {
		end, ok := ctx.Deadline()
		if left = time.Until(end); !ok {
			t.Error("the mint has no time limit")
		}
		return nil
	}
	// The spelling of the owner and of the repository does not count.
	out := s.token(`{"owner":"aCME","repo":"SHOP-web"}`)
	g := acmeGrant()
	if out.Token != "ghs_FAKETOKEN01" || out.ExpiresAt != s.now.Add(time.Hour).UTC().Format(time.RFC3339) ||
		!maps.Equal(out.Permissions, g.Permissions) || len(out.Missing) != 0 {
		t.Fatalf("reply %+v", out)
	}
	if left <= 20*time.Second || left > 25*time.Second {
		t.Errorf("the mint may take %v; want at most 25 seconds for the whole request", left)
	}
	in := s.gh.call(0)
	if s.gh.callCount() != 1 || in.App != "main" || in.Owner != "Acme" || in.ClientID != "Iv1.abc" || !in.AppStep ||
		!slices.Equal(in.Repos, g.Repos) || !maps.Equal(in.Permissions, g.Permissions) {
		t.Fatalf("%d mints, the first %+v; want exactly the grant", s.gh.callCount(), in)
	}
	rows := s.rec.snapshot()
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.Outcome != OutcomeMinted || r.Provider != ProviderGitHub || r.Subject != "Acme" || r.Repos != 3 || r.Request != stepReq ||
		r.Profile != "app:"+stepInst || r.Tier != TierBox || r.SessionID != stepID || r.Installation != 777 || !r.Expires.Equal(s.now.Add(time.Hour)) ||
		r.ScopeHash == "" || r.Narrowed != permission.PerTask {
		t.Fatalf("row %+v", r)
	}
	s.noTokenIn()
	// The question was about this very token: before it was made, after it, and after its row.
	want := permission.GitHubTarget("acme", "main", "Iv1.abc", g.Repos, []string{"contents:read", "vulnerability_alerts:read"})
	asks := s.ap.asked()
	if len(asks) != 3 {
		t.Fatalf("%d checks, want 3", len(asks))
	}
	for i, a := range asks {
		if (permission.Power{Targets: []permission.Target{a.t}}).Digest() != (permission.Power{Targets: []permission.Target{want}}).Digest() || a.a.RequestID != stepReq {
			t.Errorf("check %d: %+v, want %+v", i, a.t, want)
		}
	}
	// The other owner is asked with its own App, repositories and permissions.
	out = s.token(`{"owner":"other","repo":"docs-site"}`)
	if in := s.gh.call(1); in.App != "second" || in.Owner != "other" || in.ClientID != "Iv1.def" || !slices.Equal(in.Repos, []string{"docs-site"}) ||
		!maps.Equal(in.Permissions, map[string]string{"metadata": "read"}) || !maps.Equal(out.Permissions, in.Permissions) {
		t.Fatalf("the other owner's mint %+v", in)
	}
	s.held(2)
}

func TestStepGitHubRefused(t *testing.T) {
	expired := func(s *ghStep) *httptest.ResponseRecorder {
		*s.now = s.now.Add(16 * time.Minute)
		return s.ask(acmeBody)
	}
	ends := func() StepGrant {
		g := ghGrant(acmeGrant(), otherGrant())
		g.TTL, g.Approval.Ends = time.Hour, time.Unix(1_800_000_000, 0).Add(10*time.Minute)
		return g
	}
	from := func(box, tok string) func(*ghStep) *httptest.ResponseRecorder {
		return func(s *ghStep) *httptest.ResponseRecorder {
			if tok == "" {
				return callFrom(s.b, "/v1/github/token", box, s.tok, acmeBody)
			}
			return callFrom(s.b, "/v1/github/token", box, tok, acmeBody)
		}
	}
	for name, tc := range map[string]struct {
		grant *StepGrant
		ask   func(*ghStep) *httptest.ResponseRecorder
		want  Outcome
	}{
		"another box":              {ask: from("ab-step-0000000000000000", ""), want: OutcomeDeniedBox},
		"the box of a session":     {ask: from(testBox, ""), want: OutcomeDeniedBox},
		"another nonce":            {ask: from(stepBox, Token(secret, stepID, nonceB)), want: OutcomeDeniedSession},
		"a session's own token":    {ask: from(testBox, tokA(stepID)), want: OutcomeDeniedSession},
		"another owner":            {ask: func(s *ghStep) *httptest.ResponseRecorder { return s.ask(`{"owner":"acme-two"}`) }, want: OutcomeDeniedScope},
		"no owner's name":          {ask: func(s *ghStep) *httptest.ResponseRecorder { return s.ask(`{"owner":"../acme"}`) }, want: OutcomeDeniedScope},
		"another repository":       {ask: func(s *ghStep) *httptest.ResponseRecorder { return s.ask(`{"owner":"acme","repo":"docs-site"}`) }, want: OutcomeDeniedScope},
		"no repository's name":     {ask: func(s *ghStep) *httptest.ResponseRecorder { return s.ask(`{"owner":"acme","repo":".."}`) }, want: OutcomeDeniedScope},
		"after its lifetime":       {ask: expired, want: OutcomeDeniedSession},
		"after the approval ended": {grant: new(ends()), ask: expired, want: OutcomeDeniedSession},
		"a step that uses AWS only": {grant: new(stepGrant(StepConn{Conn: connA(), Actions: stepActions})),
			ask: from(stepBox, ""), want: OutcomeDeniedScope},
		"a step that is gone": {ask: func(s *ghStep) *httptest.ResponseRecorder { s.b.RemoveStep(stepID); return s.ask(acmeBody) }, want: OutcomeDeniedSession},
		"the approval says no": {ask: func(s *ghStep) *httptest.ResponseRecorder { s.says(permission.ErrNotApproved); return s.ask(acmeBody) },
			want: OutcomeDeniedApproval},
		"the approval cannot be read": {ask: func(s *ghStep) *httptest.ResponseRecorder {
			s.says(errors.New("disk I/O error"))
			return s.ask(acmeBody)
		},
			want: OutcomeUnresolved},
	} {
		t.Run(name, func(t *testing.T) {
			g := ghGrant(acmeGrant(), otherGrant())
			if tc.grant != nil {
				g = *tc.grant
			}
			s := ghStepOf(t, g, map[string]SessionView{"claude-3": ghLive()})
			w := tc.ask(s)
			noGitHub(t, w)
			if s.gh.callCount() != 0 || s.gh.lists.Load() != 0 {
				t.Fatalf("%d mints, %d lists; want none", s.gh.callCount(), s.gh.lists.Load())
			}
			rows := s.rec.snapshot()
			if len(rows) != 1 || rows[0].Outcome != tc.want || rows[0].Provider != ProviderGitHub || rows[0].Tier != TierBox || rows[0].SessionID != stepID {
				t.Fatalf("rows %+v; want one %s", rows, tc.want)
			}
			if name == "no owner's name" && rows[0].Subject != "" {
				t.Errorf("a name that is no login was stored: %q", rows[0].Subject)
			}
			s.held(0)
		})
	}
}

func TestStepGitHubEndsWithTheStep(t *testing.T) {
	// late is what the request gets when during happens while its token is made.
	late := func(t *testing.T, during func(s *ghStep)) (*ghStep, *httptest.ResponseRecorder) {
		s := newGHStep(t)
		s.token(`{"owner":"other"}`) // one that was handed out before
		s.gh.mint = func(context.Context, ghapp.MintInput) error { during(s); return nil }
		w := s.ask(acmeBody)
		if strings.Contains(w.Body.String(), "ghs_") {
			t.Fatalf("a token left: %d %s", w.Code, w.Body)
		}
		s.noTokenIn()
		return s, w
	}
	t.Run("every token is revoked, and the end waits for it", func(t *testing.T) {
		g := ghGrant(acmeGrant(), otherGrant())
		g.TTL = 3 * time.Hour
		s := ghStepOf(t, g, nil)
		s.gh.life = 2 * time.Hour
		first := s.token(acmeBody)
		*s.now = s.now.Add(115 * time.Minute) // near its end: the next one is new, and the old one is listed still
		if s.token(acmeBody).Token == first.Token {
			t.Fatal("no second token")
		}
		s.token(`{"owner":"other"}`)
		s.held(3)
		var done atomic.Int32
		s.gh.revokeFn = func(context.Context, string) error { time.Sleep(20 * time.Millisecond); done.Add(1); return nil }
		Hooks{B: s.b}.EndStep(stepID)
		if done.Load() != 3 {
			t.Fatalf("the step ended with %d of 3 tokens revoked", done.Load())
		}
		rows := revokeRows(s.rec)
		if len(rows) != 3 {
			t.Fatalf("rows %+v", rows)
		}
		for _, r := range rows {
			if r.Outcome != OutcomeRevoked || r.SessionID != stepID || r.Tier != TierBox || r.Provider != ProviderGitHub || r.Subject == "" {
				t.Errorf("row %+v", r)
			}
		}
		s.nothingLeft()
		s.noTokenIn()
	})
	t.Run("a GitHub that does not answer holds the end for one time limit", func(t *testing.T) {
		s := newGHStep(t)
		const each = 500 * time.Millisecond
		s.b.ghTokenTimeout = each
		s.token(acmeBody)
		s.token(`{"owner":"other"}`)
		s.gh.revokeFn = func(ctx context.Context, tok string) error { <-ctx.Done(); return fmt.Errorf("%s: %w", tok, ctx.Err()) }
		start := time.Now()
		s.b.RemoveStep(stepID)
		if d := time.Since(start); d < each || d >= 2*each {
			t.Errorf("the end took %v; want the limit of one call, %v", d, each)
		}
		if got := outcomes(revokeRows(s.rec)); !slices.Equal(got, []Outcome{OutcomeRevokeFailed, OutcomeRevokeFailed}) {
			t.Fatalf("rows %v; want both tokens tried and both failures kept", got)
		}
		s.nothingLeft()
		s.noTokenIn()
	})
	t.Run("a step that got no token ends at once", func(t *testing.T) {
		s := newGHStep(t)
		s.b.RemoveStep(stepID)
		if len(s.gh.revokedList()) != 0 || len(s.rec.snapshot()) != 0 {
			t.Fatal("something was revoked")
		}
	})
	t.Run("the end waits for a revoke that began before it", func(t *testing.T) {
		s := newGHStep(t)
		s.token(acmeBody)
		began, release := make(chan struct{}), make(chan struct{})
		s.gh.revokeFn = func(context.Context, string) error { close(began); <-release; return nil }
		s.says(permission.ErrNotApproved)
		noGitHub(t, s.ask(acmeBody))
		<-began
		ended := make(chan struct{})
		go func() { s.b.RemoveStep(stepID); close(ended) }()
		select {
		case <-ended:
			t.Fatal("the step ended while its token still worked")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		<-ended
		s.nothingLeft()
	})
	t.Run("the next step waits for one that was never ended", func(t *testing.T) {
		s := newGHStep(t)
		s.token(acmeBody)
		*s.now = s.now.Add(20 * time.Minute)
		var done atomic.Bool
		s.gh.revokeFn = func(context.Context, string) error { time.Sleep(20 * time.Millisecond); done.Store(true); return nil }
		addStep(t, s.b, nextGrant())
		if !done.Load() {
			t.Fatal("the next step was let start while the token of an old one still worked")
		}
		s.nothingLeft()
	})
	t.Run("the next step waits once for all that were never ended", func(t *testing.T) {
		s := newGHStep(t)
		const each = 500 * time.Millisecond
		s.b.ghTokenTimeout = each
		s.token(acmeBody)
		for _, hex := range []string{"1111111111111111", "2222222222222222"} {
			g := ghGrant(acmeGrant())
			g.ID, g.Box = "step-"+hex, "ab-step-"+hex
			if w := callFrom(s.b, "/v1/github/token", g.Box, addStep(t, s.b, g), acmeBody); w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
		}
		*s.now = s.now.Add(20 * time.Minute)
		s.gh.revokeFn = func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
		start := time.Now()
		addStep(t, s.b, nextGrant())
		if d := time.Since(start); d < each || d >= 2*each {
			t.Errorf("the next step waited %v; want the limit of one call, %v", d, each)
		}
		if got := outcomes(revokeRows(s.rec)); len(got) != 3 {
			t.Errorf("rows %v; want the tokens of all three tried", got)
		}
		s.nothingLeft()
	})
	for name, again := range map[string]error{"works": nil, "fails too": errors.New("bad gateway")} {
		t.Run("a revoke that failed after a no is tried once more at the end, and "+name, func(t *testing.T) {
			s := newGHStep(t)
			given := s.token(acmeBody).Token
			var tries atomic.Int32
			s.gh.revokeFn = func(_ context.Context, tok string) error {
				if tries.Add(1) == 1 {
					return fmt.Errorf("%s: bad gateway", tok)
				}
				return again
			}
			s.says(permission.ErrNotApproved)
			for range 3 {
				noGitHub(t, s.ask(acmeBody))
			}
			s.b.revokeWG.Wait()
			if n := tries.Load(); n != 1 {
				t.Fatalf("%d tries before the end; a step that goes on asking must not cause more", n)
			}
			s.b.RemoveStep(stepID)
			last := OutcomeRevoked
			if again != nil {
				last = OutcomeRevokeFailed
			}
			if got := outcomes(revokeRows(s.rec)); !slices.Equal(s.gh.revokedList(), []string{given, given}) || !slices.Equal(got, []Outcome{OutcomeRevokeFailed, last}) {
				t.Fatalf("%d tries, rows %v; want one more, with its row", tries.Load(), got)
			}
			s.held(0)
			s.noTokenIn()
		})
	}
	t.Run("one more try does not make the end longer", func(t *testing.T) {
		s := newGHStep(t)
		const each = 500 * time.Millisecond
		s.b.ghTokenTimeout = each
		s.token(acmeBody)
		s.gh.revokeFn = func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
		s.says(permission.ErrNotApproved)
		noGitHub(t, s.ask(acmeBody))
		start := time.Now()
		s.b.RemoveStep(stepID)
		if d := time.Since(start); d >= 2*each {
			t.Errorf("the end took %v; want no more than the limit of one call, %v", d, each)
		}
		s.held(0)
	})
	t.Run("no time is left for one more try", func(t *testing.T) {
		s := newGHStep(t)
		s.b.ghTokenTimeout = 20 * time.Millisecond
		s.token(acmeBody)
		s.gh.revokeErr = errors.New("bad gateway")
		s.rec.onRow = func(r Row) {
			if r.Outcome == OutcomeRevokeFailed {
				time.Sleep(time.Second) // the store is slow, and the end waits for this row
			}
		}
		s.says(permission.ErrNotApproved)
		noGitHub(t, s.ask(acmeBody))
		s.b.RemoveStep(stepID)
		if rows, tries := revokeRows(s.rec), s.gh.revokedList(); len(rows) != 1 || len(tries) != 1 {
			t.Fatalf("%d rows for %d tries; want no row for a try that was not made", len(rows), len(tries))
		}
	})
	t.Run("the end waits for the revokes of two refusals", func(t *testing.T) {
		s := newGHStep(t)
		first, release := s.token(acmeBody).Token, make(chan struct{})
		s.gh.revokeFn = func(_ context.Context, tok string) error {
			if tok == first {
				<-release
			}
			return nil
		}
		s.says(permission.ErrNotApproved)
		noGitHub(t, s.ask(acmeBody))
		s.says(nil)
		s.token(acmeBody)
		s.says(permission.ErrNotApproved)
		noGitHub(t, s.ask(acmeBody))
		ended := make(chan struct{})
		go func() { s.b.RemoveStep(stepID); close(ended) }()
		select {
		case <-ended:
			t.Error("the step ended while its first token still worked")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		<-ended
		s.nothingLeft()
	})
	t.Run("it ends while the approval is asked", func(t *testing.T) {
		s := newGHStep(t)
		s.token(`{"owner":"other"}`)
		s.ap.hook = func() { s.b.RemoveStep(stepID) }
		noGitHub(t, s.ask(acmeBody))
		if s.gh.callCount() != 1 {
			t.Fatalf("%d mints; want none for a step that is over", s.gh.callCount())
		}
		s.nothingLeft()
	})
	t.Run("a mint that comes back after the end", func(t *testing.T) {
		s, w := late(t, func(s *ghStep) { s.b.RemoveStep(stepID) })
		noGitHub(t, w)
		s.nothingLeft()
	})
	t.Run("a mint that comes back after the lifetime", func(t *testing.T) {
		s, w := late(t, func(s *ghStep) { *s.now = s.now.Add(16 * time.Minute) })
		noGitHub(t, w)
		s.nothingLeft()
	})
	t.Run("the approval ends during the mint", func(t *testing.T) {
		s, w := late(t, func(s *ghStep) { s.says(fmt.Errorf("%w yesterday", permission.ErrEnded)) })
		noGitHub(t, w)
		// The end also revokes the token handed out before, on its own: that row can come before or after this one.
		rows := s.rec.snapshot()
		i := slices.Index(outcomes(rows), OutcomeDeniedApproval)
		if i < 0 {
			t.Fatalf("no denied row: %+v", rows)
		}
		if r := rows[i]; !r.Expires.IsZero() || r.Error != "the approval ended yesterday"+whyApprovalMint {
			t.Errorf("row %+v", r)
		}
		s.nothingLeft()
	})
	t.Run("the approval ends while the row is written", func(t *testing.T) {
		s := newGHStep(t)
		s.rec.onRow = func(r Row) {
			if r.Outcome == OutcomeMinted {
				s.says(permission.ErrNotApproved)
			}
		}
		noGitHub(t, s.ask(acmeBody))
		s.b.revokeWG.Wait()
		if got := outcomes(s.rec.snapshot()); !slices.Equal(got[:2], []Outcome{OutcomeMinted, OutcomeDeniedApproval}) {
			t.Errorf("rows %v", got)
		}
		s.nothingLeft()
	})
	t.Run("the audit row cannot be written", func(t *testing.T) {
		s := newGHStep(t)
		s.rec.recErr = errors.New("disk full")
		if w := s.ask(acmeBody); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "ghs_") {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		s.nothingLeft()
	})
	t.Run("a panic after the mint", func(t *testing.T) {
		s := newGHStep(t)
		s.rec.onRow = func(r Row) {
			if r.Outcome == OutcomeMinted {
				panic("a bug in the recorder")
			}
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			s.ask(acmeBody)
		}()
		s.nothingLeft()
	})
	t.Run("the client hangs up during the mint", func(t *testing.T) {
		s := newGHStep(t)
		ctx, hangUp := context.WithCancel(withBox(context.Background(), stepBox))
		s.gh.mint = func(ctx context.Context, _ ghapp.MintInput) error {
			hangUp()
			time.Sleep(10 * time.Millisecond)
			return ctx.Err() // cut off here, GitHub could have made a token that nobody knows
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/github/token", strings.NewReader(acmeBody)).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+s.tok)
		s.b.Handler().ServeHTTP(httptest.NewRecorder(), r)
		s.held(1)
		s.b.RemoveStep(stepID)
		s.nothingLeft()
	})
	t.Run("a token that has ended by this clock", func(t *testing.T) {
		s := newGHStep(t)
		s.gh.life = -time.Minute
		if w := s.ask(acmeBody); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "ghs_") {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		s.nothingLeft() // the clock may be the one that is wrong
	})
}

// The approval ends while a credential of AWS is made: that request takes the
// GitHub tokens of the step with it.
func TestStepGitHubEndsWhileAWSMints(t *testing.T) {
	onBothKinds(t, func(t *testing.T, s *appStep) {
		gh := &fakeGH{life: time.Hour, now: func() time.Time { return *s.now }}
		s.b.SetGitHub(gh)
		g := stepGrant(s.sc)
		g.GitHub, g.Approval.Ends = []StepGitHub{acmeGrant()}, s.now.Add(time.Minute)
		tok := addStep(t, s.b, g)
		if w := callFrom(s.b, "/v1/github/token", stepBox, tok, acmeBody); w.Code != 200 {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		s.fm.hook = func(MintInput) { *s.now = s.now.Add(2 * time.Minute) }
		refusedPlainly(t, s.call(tok))
		s.b.revokeWG.Wait()
		if got := gh.revokedList(); len(got) != 1 {
			t.Fatalf("revoked %d tokens; want the one it was given", len(got))
		}
	})
	// The request says no when it is told that AWS narrows the credential now.
	for name, no := range map[string]error{"not approved": permission.ErrNotApproved, "ended": permission.ErrEnded} {
		t.Run("narrowed, and "+name, func(t *testing.T) {
			r := newSSOStep(t, permission.NotNarrowed, true)
			r.b.RemoveStep(stepID)
			gh := &stepGH{fakeGH: &fakeGH{life: time.Hour, now: func() time.Time { return *r.now }}}
			gh.mint = func(_ context.Context, in ghapp.MintInput) error {
				if in.Owner == "other" {
					return &ghapp.NotInstalledError{Owner: "other"}
				}
				return nil
			}
			r.b.SetGitHub(gh)
			g := stepGrant(r.sc)
			g.GitHub = []StepGitHub{acmeGrant(), otherGrant()}
			for _, o := range g.GitHub {
				r.ap.power.Targets = append(r.ap.power.Targets, o.target(o.Repos))
			}
			tok := addStep(t, r.b, g)
			// The run has something else to tell too, which stays; the no goes before it.
			noGitHub(t, callFrom(r.b, "/v1/github/token", stepBox, tok, `{"owner":"other"}`))
			if w := callFrom(r.b, "/v1/github/token", stepBox, tok, acmeBody); w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			r.ap.narrowedErr = no
			refusedPlainly(t, r.call(tok))
			r.b.revokeWG.Wait()
			if got := gh.revokedList(); len(got) != 1 {
				t.Errorf("revoked %d tokens; want the one it was given", len(got))
			}
			if err := r.b.StepRefused(stepID); !errors.Is(err, no) {
				t.Errorf("the run is told %v; want %v", err, no)
			}
		})
	}
}

// The step is gone and its tokens are off the list in one go. Every route forgets an
// id it does not find; one that came between the two would take the tokens, and the
// end would not know of their revoke.
func TestStepGitHubGoneWithItsTokens(t *testing.T) {
	for name, end := range map[string]func(b *Broker) error{
		"it ends":               func(b *Broker) error { b.RemoveStep(stepID); return nil },
		"the next step ends it": func(b *Broker) error { _, err := b.AddStep(nextGrant()); return err },
	} {
		t.Run(name, func(t *testing.T) {
			s := newGHStep(t)
			s.token(acmeBody)
			*s.now = s.now.Add(20 * time.Minute)
			var done atomic.Bool
			s.gh.revokeFn = func(context.Context, string) error { time.Sleep(20 * time.Millisecond); done.Store(true); return nil }
			s.b.mu.Lock() // this is the request, and has the lock first
			ended := make(chan error, 1)
			go func() { ended <- end(s.b) }()
			var toks []issued
			for range 50 {
				if s.b.stepOf(stepID) == nil {
					toks = s.b.forgetGitHubLocked(stepID) // what Forget does with an id that is gone
					break
				}
				time.Sleep(time.Millisecond)
			}
			s.b.mu.Unlock()
			s.b.revokeAsync(stepID, toks)
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if !done.Load() {
				t.Fatal("the step ended while its token still worked")
			}
			s.nothingLeft()
		})
	}
	// The same with the routes themselves, in any order.
	t.Run("requests on the other routes", func(t *testing.T) {
		for range 150 {
			s := newGHStep(t)
			s.token(acmeBody)
			var done atomic.Bool
			s.gh.revokeFn = func(context.Context, string) error { time.Sleep(time.Millisecond); done.Store(true); return nil }
			var stop atomic.Bool
			var asking sync.WaitGroup
			for _, path := range []string{"/v1/credentials", "/v1/static/token", "/v1/mcp/x", "/v1/aws/window"} {
				asking.Go(func() {
					for !stop.Load() {
						callFrom(s.b, path, stepBox, s.tok, `{"name":"a"}`)
					}
				})
			}
			time.Sleep(100 * time.Microsecond)
			s.b.RemoveStep(stepID)
			if !done.Load() {
				t.Error("the step ended while its token still worked")
			}
			stop.Store(true)
			asking.Wait()
			s.nothingLeft()
			if t.Failed() {
				return
			}
		}
	})
}

// A reply that comes too late for the server's own limit is lost, and nothing else:
// the next request gets that token, and the end of the step revokes it.
func TestStepGitHubLostReply(t *testing.T) {
	s := newGHStep(t)
	var slow atomic.Bool
	slow.Store(true)
	s.rec.onRow = func(r Row) {
		if r.Outcome == OutcomeMinted && slow.CompareAndSwap(true, false) {
			time.Sleep(200 * time.Millisecond)
		}
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.b.Handler().ServeHTTP(w, r.WithContext(withBox(r.Context(), stepBox)))
	}))
	srv.Config.WriteTimeout = 50 * time.Millisecond
	srv.Start()
	defer srv.Close()
	r, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/github/token", strings.NewReader(acmeBody))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+s.tok)
	if resp, err := srv.Client().Do(r); err == nil {
		resp.Body.Close()
		t.Fatalf("status %d; want a reply that is lost", resp.StatusCode)
	}
	s.held(1)
	if s.token(acmeBody).Token != s.gh.minted()[0] || s.gh.callCount() != 1 {
		t.Fatalf("%d mints; want the token of the lost reply", s.gh.callCount())
	}
	s.b.RemoveStep(stepID)
	s.nothingLeft()
}

func TestStepGitHubAtShutdown(t *testing.T) {
	s := newGHStep(t)
	s.token(`{"owner":"other"}`)
	s.gh.mint = func(context.Context, ghapp.MintInput) error { s.b.RevokeAllGitHub(context.Background()); return nil }
	w := s.ask(acmeBody)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "ghs_") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	s.nothingLeft()
	if w := s.ask(acmeBody); w.Code != http.StatusServiceUnavailable || s.gh.callCount() != 2 {
		t.Fatalf("after it: %d %s, %d mints", w.Code, w.Body, s.gh.callCount())
	}
	s.b.RemoveStep(stepID) // nothing is left to wait for

	// A step is ending: the shutdown waits for its revoke, as the end does.
	s = newGHStep(t)
	s.token(acmeBody)
	began, ended := make(chan struct{}), make(chan struct{})
	var done atomic.Bool
	s.gh.revokeFn = func(context.Context, string) error {
		close(began)
		time.Sleep(30 * time.Millisecond)
		done.Store(true)
		return nil
	}
	go func() { s.b.RemoveStep(stepID); close(ended) }()
	<-began
	s.b.RevokeAllGitHub(context.Background())
	if !done.Load() {
		t.Error("the shutdown did not wait for the revoke of a step that was ending")
	}
	<-ended
	s.nothingLeft()

	// It comes while the App's list is read: no second mint starts.
	s = newGHStep(t)
	s.gh.mint = func(context.Context, ghapp.MintInput) error { return &ghapp.ScopeError{Msg: "not accessible"} }
	s.gh.repos = func(context.Context) (ghapp.RepoList, error) {
		s.b.RevokeAllGitHub(context.Background())
		return ghapp.RepoList{Names: []string{"shop-web"}}, nil
	}
	if w := s.ask(acmeBody); w.Code != http.StatusServiceUnavailable || s.gh.callCount() != 1 {
		t.Fatalf("during the list: %d %s, %d mints", w.Code, w.Body, s.gh.callCount())
	}
	s.held(0)
}

func TestStepGitHubSecondRequestUsesTheCache(t *testing.T) {
	s := newGHStep(t)
	first := s.token(acmeBody)
	if again := s.token(`{"owner":"ACME","repo":"old-tool"}`); again.Token != first.Token || again.ExpiresAt != first.ExpiresAt {
		t.Fatalf("second %+v, first %+v", again, first)
	}
	if s.gh.callCount() != 1 || len(s.ap.asked()) != 4 {
		t.Fatalf("%d mints, %d checks; want one mint, and one check more for the second request", s.gh.callCount(), len(s.ap.asked()))
	}
	s.says(permission.ErrEnded)
	noGitHub(t, s.ask(acmeBody))
	s.nothingLeft()
	if s.gh.callCount() != 1 {
		t.Fatalf("%d mints", s.gh.callCount())
	}

	// One for more than would be asked for now is not given again.
	s = newGHStep(t)
	first = s.token(acmeBody)
	sp := s.b.stepOf(stepID)
	s.b.steps.mu.Lock()
	sp.missing["acme"] = []string{"old-tool"}
	s.b.steps.mu.Unlock()
	if out := s.token(acmeBody); out.Token == first.Token || !slices.Equal(out.Missing, []string{"old-tool"}) || len(s.gh.call(1).Repos) != 2 {
		t.Fatalf("a cached token for all three was given for two: %+v", out)
	}

	// The end of the approval that is known here does the same.
	g := ghGrant(acmeGrant())
	g.Approval.Ends = s.now.Add(10 * time.Minute)
	s = ghStepOf(t, g, nil)
	s.token(acmeBody)
	*s.now = s.now.Add(10 * time.Minute)
	noGitHub(t, s.ask(acmeBody))
	s.nothingLeft()
	if err := s.b.StepRefused(stepID); !errors.Is(err, permission.ErrEnded) {
		t.Errorf("the run is told %v", err)
	}
}

func TestStepGitHubOneRepositoryIsGone(t *testing.T) {
	// github refuses a token for a repository the App does not reach.
	github := func(s *ghStep, reaches ...string) {
		s.gh.mint = func(_ context.Context, in ghapp.MintInput) error {
			for _, r := range in.Repos {
				if !hasRepo(reaches, r) {
					return &ghapp.ScopeError{Msg: "a repository is not accessible to the parent installation"}
				}
			}
			return nil
		}
	}
	list := func(names ...string) func(context.Context) (ghapp.RepoList, error) {
		return func(context.Context) (ghapp.RepoList, error) { return ghapp.RepoList{Names: names}, nil }
	}
	t.Run("the token is for the rest", func(t *testing.T) {
		s := newGHStep(t)
		var ends []time.Time
		github(s, "shop-web", "shop-api", "docs-site")
		inner := s.gh.mint
		s.gh.mint = func(ctx context.Context, in ghapp.MintInput) error {
			end, _ := ctx.Deadline()
			ends = append(ends, end)
			return inner(ctx, in)
		}
		s.gh.repos = func(ctx context.Context) (ghapp.RepoList, error) {
			end, _ := ctx.Deadline()
			ends = append(ends, end)
			if len(s.creds.rows) != 1 {
				t.Error("the list was read before its audit row")
			}
			return ghapp.RepoList{Names: []string{"docs-site", "Shop-Web", "shop-api"}}, nil
		}
		out := s.token(acmeBody)
		if !slices.Equal(out.Missing, []string{"old-tool"}) {
			t.Fatalf("missing %v", out.Missing)
		}
		if in := s.gh.call(1); s.gh.callCount() != 2 || !slices.Equal(in.Repos, []string{"shop-web", "Shop-API"}) || !in.AppStep || in.ClientID != "Iv1.abc" ||
			!maps.Equal(in.Permissions, acmeGrant().Permissions) {
			t.Fatalf("%d mints, the last %+v; want the approved ones that are left", s.gh.callCount(), in)
		}
		if len(ends) != 3 || !ends[0].Equal(ends[1]) || !ends[0].Equal(ends[2]) {
			t.Errorf("time limits %v; want one for the whole request", ends)
		}
		want := CredEvent{Action: CredGitHubReposListed, Kind: credfile.KindGitHubApp, Actor: "app:" + stepInst, Detail: "main Acme"}
		if len(s.creds.rows) != 1 || s.creds.rows[0] != want {
			t.Errorf("events %+v, want %+v", s.creds.rows, want)
		}
		if r := lastRow(s.rec); r.Outcome != OutcomeMinted || r.Repos != 2 {
			t.Errorf("row %+v; want 2 repositories", r)
		}
		// Before each mint, and twice before the token left; the last three about the two that are left.
		asks := s.ap.asked()
		if len(asks) != 4 || len(asks[0].t.Repos) != 3 {
			t.Fatalf("checks %+v", asks)
		}
		for _, a := range asks[1:] {
			if !slices.Equal(a.t.Repos, []string{"shop-api", "shop-web"}) {
				t.Errorf("asked about %v", a.t.Repos)
			}
		}
		// The next one is from the cache, and says the same; so does a new one.
		if again := s.token(acmeBody); again.Token != out.Token || !slices.Equal(again.Missing, out.Missing) {
			t.Fatalf("second %+v", again)
		}
		s.b.mu.Lock()
		clear(s.b.ghCache)
		s.b.mu.Unlock()
		if again := s.token(acmeBody); again.Token == out.Token || !slices.Equal(again.Missing, out.Missing) {
			t.Fatalf("a new token: %+v", again)
		}
		if s.gh.callCount() != 3 || s.gh.lists.Load() != 1 {
			t.Fatalf("%d mints, %d lists; want one list in the life of the step", s.gh.callCount(), s.gh.lists.Load())
		}
		if err := s.b.StepRefused(stepID); err != nil {
			t.Errorf("the run is told %v", err)
		}
		s.held(2)
		s.b.RemoveStep(stepID)
		s.nothingLeft()
	})
	t.Run("another one goes later", func(t *testing.T) {
		s := newGHStep(t)
		github(s, "shop-web", "shop-api")
		s.gh.repos = list("shop-web", "shop-api")
		s.token(acmeBody)
		s.b.mu.Lock()
		clear(s.b.ghCache)
		s.b.mu.Unlock()
		github(s, "shop-web", "old-tool") // one is back, and is one of the grant
		s.gh.repos = list("shop-web", "old-tool")
		if out := s.token(acmeBody); !slices.Equal(out.Missing, []string{"Shop-API"}) || !slices.Equal(s.gh.call(3).Repos, []string{"shop-web", "old-tool"}) {
			t.Fatalf("missing %v, asked for %v", out.Missing, s.gh.call(3).Repos)
		}
	})
	for name, tc := range map[string]struct {
		repos func(context.Context) (ghapp.RepoList, error)
	}{
		"the App reaches all of them": {list("shop-web", "shop-api", "old-tool")},
		"the App reaches none":        {list("docs-site")},
		"the App reaches nothing":     {list()},
		"the list was cut": {func(context.Context) (ghapp.RepoList, error) {
			return ghapp.RepoList{Names: []string{"shop-web"}, Truncated: true}, nil
		}},
		"the list cannot be read": {func(context.Context) (ghapp.RepoList, error) {
			return ghapp.RepoList{}, &ghapp.APIError{Status: 502, Msg: "bad gateway"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newGHStep(t)
			s.gh.mint = func(context.Context, ghapp.MintInput) error { return &ghapp.ScopeError{Msg: "not granted"} }
			s.gh.repos = tc.repos
			noGitHub(t, s.ask(acmeBody))
			if s.gh.callCount() != 1 || s.gh.lists.Load() != 1 {
				t.Fatalf("%d mints, %d lists", s.gh.callCount(), s.gh.lists.Load())
			}
			var why *GitHubGrantError
			if err := s.b.StepRefused(stepID); !errors.As(err, &why) || why.Kind != GitHubNotGranted || why.Owner != "Acme" {
				t.Fatalf("the run is told %v", err)
			}
			if r := lastRow(s.rec); r.Outcome != OutcomeScopeError || r.Request != stepReq {
				t.Errorf("row %+v", r)
			}
			s.held(0)
		})
	}
	t.Run("the list cannot be audited", func(t *testing.T) {
		s := newGHStep(t)
		github(s, "shop-web")
		s.gh.repos, s.creds.err = list("shop-web"), errors.New("disk full")
		w := s.ask(acmeBody)
		if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "ghs_") {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if s.gh.lists.Load() != 0 || s.gh.callCount() != 1 {
			t.Fatalf("%d lists, %d mints; want no list without its row", s.gh.lists.Load(), s.gh.callCount())
		}
		s.b.credRec = nil // nothing to write it with is the same
		if w := s.ask(acmeBody); w.Code != http.StatusServiceUnavailable || s.gh.lists.Load() != 0 {
			t.Fatalf("no recorder: %d, %d lists", w.Code, s.gh.lists.Load())
		}
		s.held(0)
	})
	t.Run("the approval ends before the second mint", func(t *testing.T) {
		s := newGHStep(t)
		github(s, "shop-web")
		s.gh.repos = func(context.Context) (ghapp.RepoList, error) {
			s.says(permission.ErrNotApproved)
			return ghapp.RepoList{Names: []string{"shop-web"}}, nil
		}
		noGitHub(t, s.ask(acmeBody))
		if s.gh.callCount() != 1 {
			t.Fatalf("%d mints", s.gh.callCount())
		}
	})
	t.Run("the approval ends during the second mint", func(t *testing.T) {
		s := newGHStep(t)
		github(s, "shop-web")
		inner := s.gh.mint
		s.gh.mint = func(ctx context.Context, in ghapp.MintInput) error {
			err := inner(ctx, in)
			if err == nil {
				s.says(permission.ErrNotApproved)
			}
			return err
		}
		s.gh.repos = list("shop-web")
		noGitHub(t, s.ask(acmeBody))
		s.nothingLeft()
	})
	t.Run("the step ends during the list", func(t *testing.T) {
		s := newGHStep(t)
		github(s, "shop-web")
		s.gh.repos = func(context.Context) (ghapp.RepoList, error) {
			s.b.RemoveStep(stepID)
			return ghapp.RepoList{Names: []string{"shop-web"}}, nil
		}
		noGitHub(t, s.ask(acmeBody))
		if s.gh.callCount() != 1 {
			t.Fatalf("%d mints; want none for a step that is over", s.gh.callCount())
		}
		if n := len(s.b.mintTimes); n != 0 {
			t.Errorf("%d rate slots are held for a step that is over", n)
		}
	})
}

func TestStepGitHubLoop(t *testing.T) {
	s := newGHStep(t)
	s.gh.mint = func(_ context.Context, in ghapp.MintInput) error {
		if in.Owner == "other" {
			return nil
		}
		return &ghapp.APIError{Status: 500, Msg: "trouble"}
	}
	for i := range mintsPerMinute {
		if w := s.ask(acmeBody); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "trouble") {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := s.ask(acmeBody); w.Code != http.StatusTooManyRequests || s.gh.callCount() != mintsPerMinute {
		t.Fatalf("one more: %d %s, %d mints", w.Code, w.Body, s.gh.callCount())
	}
	if r := lastRow(s.rec); r.Outcome != OutcomeRateLimited || r.Subject != "Acme" || r.Request != stepReq {
		t.Fatalf("row %+v", r)
	}
	s.token(`{"owner":"other"}`)
	*s.now = s.now.Add(time.Minute)
	if w := s.ask(acmeBody); w.Code != http.StatusBadGateway {
		t.Fatalf("a minute later: %d", w.Code)
	}

	// The second mint of one request counts too.
	s = newGHStep(t)
	s.gh.mint = func(_ context.Context, in ghapp.MintInput) error {
		if len(in.Repos) == 1 {
			return errors.New("cut off")
		}
		return &ghapp.ScopeError{Msg: "not accessible"}
	}
	s.gh.repos = func(context.Context) (ghapp.RepoList, error) { return ghapp.RepoList{Names: []string{"shop-web"}}, nil }
	for range 2 * mintsPerMinute {
		s.ask(acmeBody)
	}
	if s.gh.callCount() != mintsPerMinute {
		t.Fatalf("%d mints in a minute", s.gh.callCount())
	}

	// And the requests of the step are counted, those from the cache too.
	s = newGHStep(t)
	for i := range stepRequestsPerMinute {
		if w := s.ask(acmeBody); w.Code != 200 {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
		}
	}
	asked := len(s.ap.asked())
	if w := s.ask(acmeBody); w.Code != http.StatusTooManyRequests || len(s.ap.asked()) != asked {
		t.Fatalf("one more: %d %s; the approval must not be read for it", w.Code, w.Body)
	}
}

func TestStepGitHubApprovalSlow(t *testing.T) {
	t.Run("the check runs out of time", func(t *testing.T) {
		s := newGHStep(t)
		s.token(acmeBody)
		release := make(chan struct{})
		defer close(release)
		s.b.approvalTimeout = 30 * time.Millisecond
		s.ap.hook = func() { <-release }
		noGitHub(t, s.ask(acmeBody))
		s.b.revokeWG.Wait()
		if r := lastRow(s.rec); r.Outcome != OutcomeUnresolved || len(s.gh.revokedList()) != 0 {
			t.Fatalf("row %+v, revoked %v; an approval that was not read says nothing", r, s.gh.revokedList())
		}
		s.held(1)
	})
	t.Run("a no while requests run", func(t *testing.T) {
		s := ghStepOf(t, ghGrant(acmeGrant(), otherGrant()), map[string]SessionView{"claude-3": ghLive()})
		if w := ghCall(s.b, tokA("claude-3"), ghBody); w.Code != 200 {
			t.Fatalf("the session: %d", w.Code)
		}
		g := ghGrant(acmeGrant())
		g.ID, g.Box = "step-ffffffffffffffff", "ab-step-ffffffffffffffff"
		tok2 := addStep(t, s.b, g)
		if w := callFrom(s.b, "/v1/github/token", g.Box, tok2, acmeBody); w.Code != 200 {
			t.Fatalf("the other step: %d", w.Code)
		}
		s.token(`{"owner":"other"}`)
		stop := fmt.Errorf("%w: it was stopped", permission.ErrNotApproved)
		s.gh.mint = func(context.Context, ghapp.MintInput) error {
			s.gh.mint = nil
			s.says(stop) // and a request that hears it, while this one is with GitHub
			noGitHub(t, s.ask(`{"owner":"other"}`))
			s.says(nil)
			return nil
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- s.ask(acmeBody) }()
		select {
		case w := <-answered:
			noGitHub(t, w) // it was in flight when the approval said no
		case <-time.After(10 * time.Second):
			t.Fatal("the broker hangs")
		}
		s.b.revokeWG.Wait()
		got := s.gh.revokedList()
		slices.Sort(got)
		if want := s.gh.minted()[2:]; !slices.Equal(got, want) {
			t.Fatalf("revoked %v; want the two of this step, %v", got, want)
		}
		if w := ghCall(s.b, tokA("claude-3"), ghBody); w.Code != 200 || s.gh.callCount() != 4 {
			t.Fatalf("the session after it: %d, %d mints", w.Code, s.gh.callCount())
		}
	})
	t.Run("a no to its AWS credential", func(t *testing.T) {
		g := ghGrant(acmeGrant())
		g.Conns = []StepConn{{Conn: connA(), Actions: stepActions}}
		s := ghStepOf(t, g, nil)
		s.token(acmeBody)
		s.says(permission.ErrNotApproved)
		refusedPlainly(t, stepCall(s.b, s.tok, "a"))
		s.nothingLeft()
	})
}

// Nothing the broker asks of another part of CuliBox, or of GitHub, is asked with
// one of its locks held.
func TestStepGitHubHoldsNoLock(t *testing.T) {
	s := newGHStep(t)
	free := func(where string) {
		if !s.b.mu.TryLock() {
			t.Errorf("%s: with the broker's lock held", where)
			return
		}
		s.b.mu.Unlock()
		if !s.b.steps.mu.TryLock() {
			t.Errorf("%s: with the lock of the steps held", where)
			return
		}
		s.b.steps.mu.Unlock()
	}
	s.gh.mint = func(_ context.Context, in ghapp.MintInput) error {
		free("mint")
		if hasRepo(in.Repos, "old-tool") {
			return &ghapp.ScopeError{Msg: "not accessible"}
		}
		return nil
	}
	s.gh.repos = func(context.Context) (ghapp.RepoList, error) {
		free("list")
		return ghapp.RepoList{Names: []string{"shop-web", "shop-api"}}, nil
	}
	s.gh.revokeFn = func(context.Context, string) error { free("revoke"); return nil }
	s.ap.hook = func() { free("approval") }
	s.creds.on = func() { free("the list's row") }
	s.rec.onRow = func(r Row) { free("row " + string(r.Outcome)) }
	s.token(acmeBody)
	s.b.RemoveStep(stepID)
	s.nothingLeft()
}

// Requests, a no and the end of the step in any order: every token GitHub made is
// revoked, once, and the last of them before the last request and the end returned.
func TestStepGitHubNoTokenIsLeft(t *testing.T) {
	var handed atomic.Int32
	defer func() {
		if handed.Load() == 0 {
			t.Error("no request got a token in any round: nothing was tested")
		}
	}()
	for round := range 60 {
		s := newGHStep(t)
		s.gh.mint = func(context.Context, ghapp.MintInput) error {
			time.Sleep(time.Duration(round%3) * 100 * time.Microsecond)
			return nil
		}
		var got sync.Map
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				var out stepGHReply
				w := s.ask([]string{acmeBody, `{"owner":"other"}`}[i%2])
				if json.Unmarshal(w.Body.Bytes(), &out) == nil && out.Token != "" {
					got.Store(out.Token, true)
					handed.Add(1)
				}
			})
		}
		if round%2 == 1 {
			wg.Go(func() { s.says(permission.ErrNotApproved) })
		}
		wg.Go(func() {
			time.Sleep(time.Duration(round%7) * 60 * time.Microsecond)
			switch round % 5 {
			case 4:
				s.b.RevokeAllGitHub(context.Background())
			default:
				s.b.RemoveStep(stepID)
			}
		})
		wg.Wait()
		s.b.RemoveStep(stepID)
		revoked := s.gh.revokedList()
		got.Range(func(tok, _ any) bool {
			if !slices.Contains(revoked, tok.(string)) {
				t.Errorf("round %d: a token that was handed out works after the end", round)
			}
			return true
		})
		if s.gh.callCount() > 0 {
			s.nothingLeft()
		}
	}
}

func TestAddStepGitHub(t *testing.T) {
	b, _, _, _ := ghSetup(t, nil)
	hundredOne := make([]string, 101)
	for i := range hundredOne {
		hundredOne[i] = fmt.Sprintf("shop-%d", i)
	}
	for name, edit := range map[string]func(g *StepGrant){
		"a write":                     func(g *StepGrant) { g.GitHub[0].Permissions["contents"] = "write" },
		"an unknown permission":       func(g *StepGrant) { g.GitHub[0].Permissions["administration"] = "read" },
		"no permission":               func(g *StepGrant) { g.GitHub[0].Permissions = nil },
		"no repository":               func(g *StepGrant) { g.GitHub[0].Repos = nil },
		"a repository with no name":   func(g *StepGrant) { g.GitHub[0].Repos = []string{"shop-web", ""} },
		"more than 100 repositories":  func(g *StepGrant) { g.GitHub[0].Repos = hundredOne },
		"an owner twice":              func(g *StepGrant) { g.GitHub[1].Owner = "ACME" },
		"no owner":                    func(g *StepGrant) { g.GitHub[0].Owner = "" },
		"a personal token":            func(g *StepGrant) { g.GitHub[0].App, g.GitHub[0].ClientID = "", "" },
		"an App with no client id":    func(g *StepGrant) { g.GitHub[0].ClientID = "" },
		"an App that has two names":   func(g *StepGrant) { g.GitHub[0].App = "main:x" },
		"neither AWS nor GitHub":      func(g *StepGrant) { g.GitHub = nil },
		"no permission request":       func(g *StepGrant) { g.Approval = StepApproval{} },
		"a bad connection beside it":  func(g *StepGrant) { g.Conns = []StepConn{{Conn: connA()}} },
		"a bad owner beside a good A": func(g *StepGrant) { g.GitHub[1].Repos = nil },
	} {
		g := ghGrant(acmeGrant(), otherGrant())
		edit(&g)
		if tok, err := b.AddStep(g); err == nil || tok != "" {
			t.Errorf("%s: AddStep = %q, %v; want refused", name, tok, err)
		}
		if b.stepOf(stepID) != nil {
			t.Fatalf("%s: a refused grant left a principal", name)
		}
	}

	// GitHub alone is enough. What the caller does with its grant afterwards changes nothing.
	s := newGHStep(t)
	s.b.RemoveStep(stepID)
	g := ghGrant(acmeGrant())
	g.GitHub[0].Repos = append(g.GitHub[0].Repos, "SHOP-WEB") // the same one again
	s.tok = addStep(t, s.b, g)
	g.GitHub[0].Repos[0], g.GitHub[0].Permissions["contents"] = "docs-site", "write"
	s.gh.mint = func(_ context.Context, in ghapp.MintInput) error { // nor what the minter does with its input
		defer func() { in.Repos[0], in.Permissions["issues"] = "docs-site", "read" }()
		if !slices.Equal(in.Repos, acmeGrant().Repos) || !maps.Equal(in.Permissions, acmeGrant().Permissions) {
			t.Errorf("asked for %v %v", in.Repos, in.Permissions)
		}
		return nil
	}
	s.token(acmeBody)
	s.b.mu.Lock()
	clear(s.b.ghCache)
	s.b.mu.Unlock()
	s.token(acmeBody)
	if w := stepCall(s.b, s.tok, "a"); w.Code != http.StatusForbidden { // it has no AWS connection
		t.Errorf("AWS: %d %s", w.Code, w.Body)
	}

	// The box of such a step gets its socket, the broker's address and its token:
	// nothing for AWS, and not the folder with the git helper of sessions.
	for _, goos := range []string{"linux", "darwin"} {
		h, _, root := stepHooks(t, goos)
		ms, env, err := h.StepAccess(ghGrant(acmeGrant()))
		if err != nil {
			t.Fatal(err)
		}
		want := []box.Mount{{Host: filepath.Join(root, "broker", "b", stepHex), Box: SockBoxDir}}
		if goos == "darwin" {
			want = nil
		}
		if !slices.Equal(ms, want) {
			t.Errorf("%s: mounts %+v", goos, ms)
		}
		tok, _ := envOf(env, TokenEnv)
		if len(env) != 2 || env[0] != "AGENTBOX_BROKER="+h.EP.BoxURL || !strings.HasPrefix(tok, stepID+".") {
			t.Errorf("%s: env %v", goos, env)
		}
		if dirs, _ := filepath.Glob(filepath.Join(root, "broker", "binding-*")); len(dirs) != 0 {
			t.Errorf("%s: binding folders %v", goos, dirs)
		}
		h.EndStep(stepID)
	}
	// With AWS beside it the AWS part is what it was, and nothing of GitHub is added.
	h, _, _ := stepHooks(t, "linux")
	both := ghGrant(acmeGrant())
	both.Conns = []StepConn{{Conn: connA(), Actions: stepActions}}
	ms, env, err := h.StepAccess(both)
	if err != nil || len(ms) != 2 || ms[0].Box != BoxDir {
		t.Fatalf("mounts %+v, %v", ms, err)
	}
	if _, ok := envOf(env, "AWS_PROFILE"); !ok || slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "GH_") || strings.HasPrefix(kv, "GIT_") }) {
		t.Errorf("env %v", env)
	}
	h.EndStep(stepID)
}

func TestStepRefusedSaysGitHub(t *testing.T) {
	const page = "https://github.com/apps/main/installations/new"
	for name, tc := range map[string]struct {
		err       error
		kind, url string
		outcome   Outcome
	}{
		"not granted":   {&ghapp.ScopeError{Msg: "permissions requested are not granted"}, GitHubNotGranted, "", OutcomeScopeError},
		"not installed": {&ghapp.NotInstalledError{Owner: "Acme", InstallURL: page}, GitHubNotInstalled, page, OutcomeNotInstalled},
		"a bad link":    {&ghapp.NotInstalledError{Owner: "Acme", InstallURL: "javascript:x"}, GitHubNotInstalled, "", OutcomeNotInstalled},
		"no link":       {ghapp.ErrNotInstalled, GitHubNotInstalled, "", OutcomeNotInstalled},
	} {
		t.Run(name, func(t *testing.T) {
			s := newGHStep(t)
			s.gh.mint = func(_ context.Context, in ghapp.MintInput) error {
				if in.Owner == "other" {
					return nil
				}
				return fmt.Errorf("wrapped: %w", tc.err)
			}
			noGitHub(t, s.ask(acmeBody))
			var why *GitHubGrantError
			err := s.b.StepRefused(stepID)
			if !errors.As(err, &why) || why.Kind != tc.kind || why.Owner != "Acme" || why.InstallURL != tc.url || !errors.Is(err, tc.err) {
				t.Fatalf("the run is told %#v", err)
			}
			if r := lastRow(s.rec); r.Outcome != tc.outcome || r.Subject != "Acme" || strings.Contains(r.Error, "javascript") {
				t.Errorf("row %+v", r)
			}
			s.token(`{"owner":"other"}`) // says nothing of acme
			if s.b.StepRefused(stepID) == nil {
				t.Fatal("another owner's token took it back")
			}
			s.gh.mint = nil
			s.token(acmeBody)
			if err := s.b.StepRefused(stepID); err != nil {
				t.Fatalf("after a token: %v", err)
			}
		})
	}
	// What the approval said goes before it.
	s := newGHStep(t)
	s.gh.mint = func(context.Context, ghapp.MintInput) error { return &ghapp.ScopeError{Msg: "no"} }
	noGitHub(t, s.ask(acmeBody))
	s.says(permission.ErrNotApproved)
	noGitHub(t, s.ask(acmeBody))
	if err := s.b.StepRefused(stepID); !errors.Is(err, permission.ErrNotApproved) {
		t.Errorf("the run is told %v", err)
	}
	// Any other failure says nothing of what GitHub was allowed, and the box is not told its words.
	s = newGHStep(t)
	s.gh.mint = func(context.Context, ghapp.MintInput) error {
		return fmt.Errorf("GitHub App %q: %w", "main", credref.ErrLocked)
	}
	if w := s.ask(acmeBody); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "main") {
		t.Errorf("a locked store: %d %s", w.Code, w.Body)
	}
	if err := s.b.StepRefused(stepID); err != nil {
		t.Errorf("a locked store: the run is told %v", err)
	}
}

// Two owners that are refused in the same second are two rows.
func TestStepGitHubRefusalNamesEachOwner(t *testing.T) {
	s := newGHStep(t)
	s.says(permission.ErrNotApproved)
	for range 3 {
		noGitHub(t, s.ask(acmeBody))
		noGitHub(t, s.ask(`{"owner":"other"}`))
	}
	rows := s.rec.snapshot()
	if len(rows) != 2 || rows[0].Subject != "Acme" || rows[1].Subject != "other" || rows[0].Outcome != OutcomeDeniedApproval {
		t.Fatalf("rows %+v", rows)
	}
}

// The broker as CuliBox builds it, over the real audit store: the list has its row,
// the token its own, the revoke too, and no file of the store has a token's text.
func TestStepGitHubInTheAuditStore(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenAudit(filepath.Join(dir, "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b := New(secret, func(string) (SessionView, bool) { return SessionView{}, false }, nil, a)
	gh := &stepGH{fakeGH: &fakeGH{life: time.Hour, now: time.Now}}
	gh.mint = func(_ context.Context, in ghapp.MintInput) error {
		if hasRepo(in.Repos, "old-tool") {
			return &ghapp.ScopeError{Msg: "not accessible"}
		}
		return nil
	}
	gh.repos = func(context.Context) (ghapp.RepoList, error) {
		return ghapp.RepoList{Names: []string{"shop-api", "shop-web"}}, nil
	}
	gh.revokeErr = errors.New("ghs_FAKETOKEN01 was not taken")
	b.SetGitHub(gh)
	b.SetApprovals(&fakeApprovals{})
	tok := addStep(t, b, ghGrant(acmeGrant()))
	if w := callFrom(b, "/v1/github/token", stepBox, tok, acmeBody); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	b.RemoveStep(stepID)
	var actor, detail string
	if err := a.db.QueryRow(`SELECT actor, detail FROM cred_audit WHERE action = ?`, CredGitHubReposListed).Scan(&actor, &detail); err != nil ||
		actor != "app:"+stepInst || detail != "main Acme" {
		t.Errorf("the list's row: %q %q, %v", actor, detail, err)
	}
	rows, err := a.StepRows(StepActor(stepInst), []string{stepID}, 10)
	if err != nil || len(rows) != 1 || rows[0].Outcome != OutcomeMinted || rows[0].Provider != ProviderGitHub || rows[0].Subject != "Acme" ||
		rows[0].Repos != 2 || rows[0].Request != stepReq || rows[0].Tier != TierBox {
		t.Errorf("the credentials of the step: %+v, %v", rows, err)
	}
	rows, err = a.ForSession(stepID, 10)
	if err != nil || len(rows) != 2 || rows[0].Outcome != OutcomeRevokeFailed || rows[0].Tier != TierBox {
		t.Errorf("all rows: %+v, %v", rows, err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, f := range files {
		if data, err := os.ReadFile(f); err != nil || bytes.Contains(data, []byte("ghs_")) {
			t.Errorf("%s has the text of a token (%v)", filepath.Base(f), err)
		}
	}
}

// The permissions for apps only are in no session's token.
func TestSessionTokenHasNoAppPermission(t *testing.T) {
	sv := ghLive()
	sv.GitHub.AppPermissions = map[string]string{"vulnerability_alerts": "read"}
	b, fg, _, _ := ghSetup(t, map[string]SessionView{"claude-3": sv})
	w := ghCall(b, tokA("claude-3"), ghBody)
	var out map[string]any
	decode(t, w, &out)
	in := fg.calls[0]
	if _, has := in.Permissions["vulnerability_alerts"]; w.Code != 200 || has || in.AppStep || in.ClientID != "" ||
		!maps.Equal(in.Permissions, config.DefaultGitHubPermissions()) {
		t.Fatalf("status %d, mint %+v", w.Code, in)
	}
	if _, has := out["missing"]; has || strings.Contains(w.Body.String(), "vulnerability") {
		t.Fatalf("a session's reply: %s", w.Body)
	}
}
