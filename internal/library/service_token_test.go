package library

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/egress"
)

const bearerValue = "s3cret-value-xyz-0123456789"

func tokenFor(name, label string, rows ...config.TokenEgress) config.StaticToken {
	return config.StaticToken{Name: name, Label: label, Egress: rows}
}

func TestTokenCandidates(t *testing.T) {
	all := []config.StaticToken{
		tokenFor("zeta", "Zeta", config.TokenEgress{Host: "mcp.example.com"}),
		tokenFor("alpha", "Alpha one", config.TokenEgress{Host: "other.example.com"}, config.TokenEgress{Host: "mcp.example.com", Port: 443}),
		tokenFor("wrong-port", "", config.TokenEgress{Host: "mcp.example.com", Port: 8443}),
		tokenFor("private", "", config.TokenEgress{Host: "mcp.example.com", Private: true, CIDR: "10.0.0.0/8"}),
		tokenFor("elsewhere", "", config.TokenEgress{Host: "api.example.com"}),
		tokenFor("none", ""),
	}
	got := TokenCandidates(all, "mcp.example.com")
	want := []TokenChoice{{Name: "alpha", Label: "Alpha one"}, {Name: "zeta", Label: "Zeta"}}
	if !slices.Equal(got, want) {
		t.Fatalf("candidates = %+v, want %+v (port 8443, a private row and another host never match; sorted by name)", got, want)
	}
	// A host spelled with capitals or a trailing dot matches after normalising.
	for _, h := range []string{"MCP.Example.COM", "mcp.example.com."} {
		if got := TokenCandidates(all, h); !slices.Equal(got, want) {
			t.Errorf("host %q: %+v", h, got)
		}
	}
	if got := TokenCandidates(all, "93.184.216.34"); len(got) != 0 {
		t.Errorf("an IP literal matched: %+v", got)
	}
	if got := TokenCandidates(nil, "mcp.example.com"); got == nil || len(got) != 0 {
		t.Errorf("no tokens must be an empty non-nil list, got %#v", got)
	}
	// The result is a copy: changing it does not change the input.
	got = TokenCandidates(all, "mcp.example.com")
	got[0].Name = "x"
	if all[1].Name != "alpha" {
		t.Error("the input changed")
	}
}

// bearerEnv is a service env whose probe answers with the token prompt and
// whose client reaches a TLS test server on example.com.
type bearerEnv struct {
	*svcEnv
	mu       sync.Mutex
	reqs     []*recorded
	handler  func(w http.ResponseWriter, r *http.Request)
	resolved []config.KeyRef
	value    string
	resErr   error
	tokens   []config.StaticToken
}

type recorded struct {
	method, path, auth, ctype, accept, body string
}

func newBearerEnv(t *testing.T, tokens ...config.StaticToken) *bearerEnv {
	t.Helper()
	b := &bearerEnv{svcEnv: newSvcEnv(t), value: bearerValue, tokens: tokens}
	b.probeErr = errSignIn()
	b.handler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, initResult)
	}
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.reqs = append(b.reqs, &recorded{r.Method, r.URL.Path, r.Header.Get("Authorization"),
			r.Header.Get("Content-Type"), r.Header.Get("Accept"), string(body)})
		h := b.handler
		b.mu.Unlock()
		h(w, r)
	}))
	b.Service.client = func(host string) *http.Client {
		if host != probeHost {
			t.Errorf("client asked for %q", host)
		}
		return c
	}
	b.Service.SetTokens(func() []config.StaticToken {
		b.mu.Lock()
		defer b.mu.Unlock()
		return slices.Clone(b.tokens)
	}, func(ref config.KeyRef) ([]byte, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.resolved = append(b.resolved, ref)
		if b.resErr != nil {
			return nil, b.resErr
		}
		return []byte(b.value), nil
	})
	return b
}

func (b *bearerEnv) requests() []*recorded {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.reqs)
}

func (b *bearerEnv) setTokens(ts ...config.StaticToken) {
	b.mu.Lock()
	b.tokens = ts
	b.mu.Unlock()
}

func exampleToken(name string) config.StaticToken {
	t := tokenFor(name, strings.ToUpper(name[:1])+name[1:], config.TokenEgress{Host: probeHost})
	t.Value = config.KeyRef{Type: "env", Var: "TOK_" + strings.ToUpper(name)}
	return t
}

func TestServiceCheckBearerListsCandidates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tokens []config.StaticToken
		want   []TokenChoice
	}{
		{"one", []config.StaticToken{exampleToken("docs"), tokenFor("other", "", config.TokenEgress{Host: "x.example.org"})},
			[]TokenChoice{{Name: "docs", Label: "Docs"}}},
		{"none", []config.StaticToken{tokenFor("other", "", config.TokenEgress{Host: "x.example.org"})}, []TokenChoice{}},
		{"two", []config.StaticToken{exampleToken("zed"), exampleToken("abc")},
			[]TokenChoice{{Name: "abc", Label: "Abc"}, {Name: "zed", Label: "Zed"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBearerEnv(t, tc.tokens...)
			res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
			if err != nil {
				t.Fatal(err)
			}
			if res.Kind != KindMCP || res.Auth != AuthBearer || res.URL != "https://example.com/mcp" || res.Host != probeHost || res.Name != "example" || res.Check == "" {
				t.Fatalf("result = %+v", res)
			}
			if !slices.Equal(res.Tokens, tc.want) {
				t.Errorf("tokens = %+v, want %+v", res.Tokens, tc.want)
			}
			// The check is staged: the verify has nothing to send until Add.
			if n := len(b.requests()); n != 0 {
				t.Errorf("Check sent %d requests to the server", n)
			}
		})
	}
}

// With no token source wired (SetTokens never called), a bearer check still
// answers, with no candidates, and Add refuses with token_choice.
func TestServiceCheckBearerWithoutTokenSource(t *testing.T) {
	e := newSvcEnv(t)
	e.probeErr = errSignIn()
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Auth != AuthBearer || res.Tokens == nil || len(res.Tokens) != 0 {
		t.Fatalf("result = %+v", res)
	}
	_, err = e.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
	if r := refusalOf(t, err); r.Code != "token_choice" {
		t.Errorf("refusal = %+v", r)
	}
}

// Other probe refusals still end the check; only needs_sign_in stages one.
func TestServiceCheckOtherRefusalsStageNothing(t *testing.T) {
	for _, code := range []string{"auth_form", "private_repo", "not_found", "private_address"} {
		e := newSvcEnv(t)
		e.probeErr = &Refusal{Code: code, Text: "words"}
		if _, err := e.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"}); refusalOf(t, err).Code != code {
			t.Errorf("%s: %v", code, err)
		}
		if n := len(e.Service.checks); n != 0 {
			t.Errorf("%s staged %d checks", code, n)
		}
	}
}

func TestServiceCheckResultBearerAlwaysHasTokens(t *testing.T) {
	b, err := json.Marshal(CheckResult{Check: "c", Kind: KindMCP, Auth: AuthBearer, URL: "https://example.com/mcp", Host: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"auth":"bearer"`) || !strings.Contains(string(b), `"tokens":[]`) {
		t.Errorf("a bearer result must always send tokens: %s", b)
	}
	b, _ = json.Marshal(CheckResult{Check: "c", Kind: KindMCP, Auth: AuthBearer, Tokens: []TokenChoice{{Name: "docs", Label: "Docs"}}})
	if !strings.Contains(string(b), `"tokens":[{"name":"docs","label":"Docs"}]`) {
		t.Errorf("token choice JSON: %s", b)
	}
	for _, r := range []CheckResult{
		{Check: "c", Kind: KindMCP, Host: "example.com"},
		{Check: "c", Kind: KindMCP, Tokens: []TokenChoice{{Name: "docs"}}},
		{Check: "c", Kind: KindSkill, Where: "x"},
	} {
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), `"tokens"`) || strings.Contains(string(b), `"auth"`) {
			t.Errorf("a non-bearer result sent auth or tokens: %s", b)
		}
	}
}

func TestServiceAddBearerVerifies(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	var rows []string
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "browser:me")
	if err != nil {
		t.Fatal(err)
	}
	reqs := b.requests()
	if len(reqs) != 1 {
		t.Fatalf("the server saw %d requests, want exactly one", len(reqs))
	}
	r := reqs[0]
	if r.method != http.MethodPost || r.path != "/mcp" || r.auth != "Bearer "+bearerValue ||
		r.ctype != "application/json" || r.accept != "application/json, text/event-stream" || r.body != string(probeInitialize) {
		t.Errorf("request = %+v", r)
	}
	if len(b.resolved) != 1 || b.resolved[0] != exampleToken("docs").Value {
		t.Errorf("resolved %+v", b.resolved)
	}
	if len(added) != 1 {
		t.Fatalf("added = %+v", added)
	}
	e := added[0]
	if e.Name != "kb" || e.Kind != KindMCP || e.Source.Type != "url" || e.Source.URL != "https://example.com/mcp" ||
		!slices.Equal(e.Needs.Hosts, []string{probeHost}) || e.Needs.Auth != AuthBearer || e.Needs.Token != "docs" || e.Added == nil || e.Added.By != "browser:me" {
		t.Errorf("entry = %+v", e)
	}
	stored, ok := b.st.Get(KindMCP, "kb")
	if !ok || stored.Needs.Token != "docs" {
		t.Fatalf("stored = %+v", stored)
	}
	// The value is in no byte the store wrote, and in no audit row.
	ej, _ := json.Marshal(e)
	rows = append(rows, string(ej))
	for _, row := range *b.st.rows {
		rows = append(rows, row.action+" "+row.name+" "+row.actor)
	}
	if raw, err := os.ReadFile(filepath.Join(b.lib, FileName)); err == nil {
		rows = append(rows, string(raw))
	}
	for _, s := range rows {
		if strings.Contains(s, bearerValue) {
			t.Errorf("the token value leaked: %.80s", s)
		}
	}
	// The check is used up.
	if _, err := b.Add(context.Background(), res.Check, AddPick{Name: "kb2", Token: "docs"}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("the check outlived its add: %v", err)
	}
}

func TestServiceAddBearerRefusals(t *testing.T) {
	ctx := context.Background()
	other := tokenFor("other", "", config.TokenEgress{Host: "x.example.org"})
	cases := []struct {
		name    string
		prep    func(b *bearerEnv, checkID string)
		pick    AddPick
		code    string
		text    string
		wantReq int
		resolve int
	}{
		{name: "a token that is not a candidate", pick: AddPick{Name: "kb", Token: "other"}, code: "token_choice",
			text: "That token cannot be sent to example.com any more. Check the address again."},
		{name: "no token named", pick: AddPick{Name: "kb"}, code: "token_choice",
			text: "That token cannot be sent to example.com any more. Check the address again."},
		{name: "the token's host was removed after the check", pick: AddPick{Name: "kb", Token: "docs"},
			prep: func(b *bearerEnv, _ string) { b.setTokens(other) }, code: "token_choice",
			text: "That token cannot be sent to example.com any more. Check the address again."},
		{name: "the token was deleted after the check", pick: AddPick{Name: "kb", Token: "docs"},
			prep: func(b *bearerEnv, _ string) { b.setTokens() }, code: "token_choice",
			text: "That token cannot be sent to example.com any more. Check the address again."},
		{name: "the token lost its https port after the check", pick: AddPick{Name: "kb", Token: "docs"},
			prep: func(b *bearerEnv, _ string) {
				b.setTokens(tokenFor("docs", "", config.TokenEgress{Host: probeHost, Port: 8443}))
			}, code: "token_choice",
			text: "That token cannot be sent to example.com any more. Check the address again."},
		{name: "401", pick: AddPick{Name: "kb", Token: "docs"}, resolve: 1, wantReq: 1,
			prep: func(b *bearerEnv, _ string) {
				b.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
			}, code: "token_refused", text: "example.com did not accept this token."},
		{name: "403", pick: AddPick{Name: "kb", Token: "docs"}, resolve: 1, wantReq: 1,
			prep: func(b *bearerEnv, _ string) {
				b.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }
			}, code: "token_refused", text: "example.com did not accept this token."},
		{name: "500", pick: AddPick{Name: "kb", Token: "docs"}, resolve: 1, wantReq: 1,
			prep: func(b *bearerEnv, _ string) {
				b.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
			}, code: "token_check_failed", text: "CuliBox could not check this token with example.com. Try again."},
		{name: "200 that is not an initialize result", pick: AddPick{Name: "kb", Token: "docs"}, resolve: 1, wantReq: 1,
			prep: func(b *bearerEnv, _ string) {
				b.handler = func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `<html>hi</html>`) }
			}, code: "token_check_failed", text: "CuliBox could not check this token with example.com. Try again."},
		{name: "locked", pick: AddPick{Name: "kb", Token: "docs"}, resolve: 1,
			prep: func(b *bearerEnv, _ string) { b.resErr = credref.ErrLocked }, code: "store_locked",
			text: "the credential store is locked; unlock it and try again"},
		{name: "a value that cannot be read", pick: AddPick{Name: "kb", Token: "docs"}, resolve: 1,
			prep: func(b *bearerEnv, _ string) {
				b.resErr = errors.New("open /home/u/secret/path: no such file " + bearerValue)
			},
			code: "token_check_failed", text: "CuliBox could not check this token with example.com. Try again."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBearerEnv(t, exampleToken("docs"), other)
			res, err := b.Check(ctx, CheckRequest{Address: "https://example.com/mcp"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.prep != nil {
				tc.prep(b, res.Check)
			}
			added, err := b.Add(ctx, res.Check, tc.pick, "u")
			r := refusalOf(t, err)
			if r.Code != tc.code || r.Text != tc.text {
				t.Errorf("refusal = {%q, %q}, want {%q, %q}", r.Code, r.Text, tc.code, tc.text)
			}
			if strings.Contains(err.Error(), bearerValue) || strings.Contains(r.Text, bearerValue) {
				t.Errorf("the value is in the error: %v", err)
			}
			if len(added) != 0 {
				t.Errorf("added = %+v", added)
			}
			if _, ok := b.st.Get(KindMCP, "kb"); ok {
				t.Error("the entry was stored")
			}
			if n := len(b.requests()); n != tc.wantReq {
				t.Errorf("the server saw %d requests, want %d", n, tc.wantReq)
			}
			if len(b.resolved) != tc.resolve {
				t.Errorf("resolved %d times, want %d", len(b.resolved), tc.resolve)
			}
			// A refusal before anything was added leaves the check to try again.
			b.resErr, b.handler = nil, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, initResult)
			}
			b.setTokens(exampleToken("docs"), other)
			if _, err := b.Add(ctx, res.Check, AddPick{Name: "kb", Token: "docs"}, "u"); err != nil {
				t.Errorf("the check was lost by the refusal: %v", err)
			}
		})
	}
}

// A 302 is a failed check, and the address it points to is never asked.
func TestServiceAddBearerRedirectNotFollowed(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	b.handler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
	if r := refusalOf(t, err); r.Code != "token_check_failed" {
		t.Errorf("refusal = %+v", r)
	}
	reqs := b.requests()
	if len(reqs) != 1 || reqs[0].path != "/mcp" {
		t.Errorf("requests = %+v: the redirect target must never be asked", reqs)
	}
}

// A name that resolves to a private address is refused by the pinned dialer:
// nothing is dialed, and the check fails.
func TestServiceAddBearerPrivateAnswerNothingDialed(t *testing.T) {
	var dialed int
	var mu sync.Mutex
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			mu.Lock()
			dialed++
			mu.Unlock()
			return nil, errors.New("must not dial")
		},
	}
	b := newBearerEnv(t, exampleToken("docs"))
	b.Service.client = func(host string) *http.Client { return egress.PinnedClient(host, d, 5*time.Second) }
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
	r := refusalOf(t, err)
	if r.Code != "token_check_failed" || strings.Contains(r.Text, "10.0.0.7") || strings.Contains(r.Text, bearerValue) {
		t.Errorf("refusal = %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if dialed != 0 {
		t.Errorf("dialed %d times", dialed)
	}
}

// The name rules are checked before the token is resolved or sent.
func TestServiceAddBearerNameChecksComeFirst(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Add(context.Background(), res.Check, AddPick{Name: "Bad Name", Token: "docs"}, "u")
	if r := refusalOf(t, err); r.Code != "bad_name" {
		t.Errorf("refusal = %+v", r)
	}
	if len(b.resolved) != 0 || len(b.requests()) != 0 {
		t.Error("a bad name still resolved or sent the token")
	}
}

// The verify takes one of the in-flight places, so it is refused when they are
// all taken.
func TestServiceAddBearerCountsAgainstInFlightCap(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxChecksInFlight; i++ {
		if !b.takeSlot() {
			t.Fatal("no free place")
		}
	}
	_, err = b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
	if r := refusalOf(t, err); r.Code != "busy" || r.Text != BusyText {
		t.Errorf("refusal = %+v", r)
	}
	if len(b.requests()) != 0 || len(b.resolved) != 0 {
		t.Error("a busy refusal still resolved or sent the token")
	}
	for i := 0; i < maxChecksInFlight; i++ {
		b.freeSlot()
	}
	if _, err := b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u"); err != nil {
		t.Errorf("after the places were freed: %v", err)
	}
	if b.running != 0 {
		t.Errorf("running = %d after the add", b.running)
	}
}

// The service lock is free while the verify runs, and the check can expire
// meanwhile: the result is looked up again by id afterwards, so an add whose
// check went away stores nothing.
func TestServiceAddBearerCheckExpiresDuringVerify(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	b.handler = func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, initResult)
	}
	type out struct {
		added []Entry
		err   error
	}
	first := make(chan out, 1)
	go func() {
		a, err := b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
		first <- out{a, err}
	}()
	<-entered
	// The service lock is free during the verify: another call is not blocked.
	done := make(chan struct{})
	go func() { b.Sweep(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Add holds the service lock while it waits for the server")
	}
	// The check expires while the verify is out.
	*b.now = b.now.Add(checkTTL + time.Minute)
	b.Sweep()
	close(release)
	o := <-first
	if !errors.Is(o.err, ErrCheckExpired) {
		t.Errorf("an add whose check went away during the verify: %v, %+v", o.err, o.added)
	}
	if _, ok := b.st.Get(KindMCP, "kb"); ok {
		t.Error("the entry was stored from an expired check")
	}
}

// Two adds of one check: the second runs its verify and stores while the
// first is still waiting for the server; the first then finds its check taken
// and stores nothing. Exactly one entry, the winner's.
func TestServiceAddBearerTwoAddsOneWins(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	b.mu.Lock()
	b.handler = func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, initResult)
	}
	b.mu.Unlock()
	type out struct {
		added []Entry
		err   error
	}
	first := make(chan out, 1)
	go func() {
		a, err := b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
		first <- out{a, err}
	}()
	<-entered
	second, err := b.Add(context.Background(), res.Check, AddPick{Name: "kb-two", Token: "docs"}, "u")
	if err != nil || len(second) != 1 || second[0].Name != "kb-two" {
		close(release)
		t.Fatalf("the second add, while the first waits: %v, %+v", err, second)
	}
	close(release)
	o := <-first
	if !errors.Is(o.err, ErrCheckExpired) {
		t.Errorf("the first add after the second stored: %v, %+v", o.err, o.added)
	}
	if _, ok := b.st.Get(KindMCP, "kb"); ok {
		t.Error("both adds of one check stored")
	}
	if calls.Load() != 2 {
		t.Errorf("%d verifies, want 2", calls.Load())
	}
}

// A verify that panics still gives its place back: the slot is freed by a
// defer, so the panic cannot leave the service one place short for good.
func TestServiceAddBearerPanicFreesSlot(t *testing.T) {
	b := newBearerEnv(t, exampleToken("docs"))
	res, err := b.Check(context.Background(), CheckRequest{Address: "https://example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	b.Service.client = func(string) *http.Client { panic("client broke") }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()
		_, _ = b.Add(context.Background(), res.Check, AddPick{Name: "kb", Token: "docs"}, "u")
	}()
	b.Service.mu.Lock()
	running := b.Service.running
	b.Service.mu.Unlock()
	if running != 0 {
		t.Fatalf("%d places still held after the panic", running)
	}
}

func TestServiceAddNoTokenPathUnchanged(t *testing.T) {
	e := newSvcEnv(t)
	e.kind = KindMCP
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://mcp.example-kb.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Auth != "" || res.Tokens != nil {
		t.Errorf("a plain MCP result carries auth or tokens: %+v", res)
	}
	added, err := e.Add(context.Background(), res.Check, AddPick{Name: "docs-kb"}, "u")
	if err != nil || len(added) != 1 || added[0].Needs.Auth != "" || added[0].Needs.Token != "" {
		t.Fatalf("added = %+v, err %v", added, err)
	}
}
