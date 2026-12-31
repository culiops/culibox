package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/hosthelper"
	"github.com/culiops/culibox/internal/proxyline"
	"github.com/culiops/culibox/internal/secretstore"
)

// cmdValues are the values of the test tokens, by the variable each is read
// from. One holds what a shell and an HTML-safe JSON encoder would touch.
var cmdValues = map[string]string{
	"CMD_OA": "oa-FAKE-value-1",
	"CMD_TG": `tg-FAKE "two" $HOME 'x' <&> \n`,
	"CMD_OR": "or-FAKE-value-3",
	"CMD_L1": "l1-FAKE-\xe9-value-4", // not UTF-8
}

func cmdToken(name, variable, env string) config.StaticToken {
	return config.StaticToken{Name: name, Value: config.KeyRef{Type: "env", Var: variable}, Env: []string{env}}
}

// cmdTokens are the project's tokens as the launcher gives them, sorted by name.
func cmdTokens() []config.StaticToken {
	oa := cmdToken("openai", "CMD_OA", "OPENAI_API_KEY")
	oa.ConfigEnv = map[string]string{"OPENAI_BASE_URL": "https://api.example.com"}
	return []config.StaticToken{oa, cmdToken("openrouter", "CMD_OR", "OPENROUTER_API_KEY"), cmdToken("telegram", "CMD_TG", "TELEGRAM_TOKEN")}
}

// cmdRig is a broker whose listeners are all open and served, as culibox does it.
type cmdRig struct {
	b    *Broker
	ep   Endpoint
	rec  *memRec
	now  *time.Time
	root string

	mu       sync.Mutex
	resolved []string         // the variables read, in order
	fails    map[string]error // by variable
	logs     bytes.Buffer
}

func (r *cmdRig) Resolve(ref config.KeyRef) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resolved = append(r.resolved, ref.Var)
	if err := r.fails[ref.Var]; err != nil {
		return nil, err
	}
	return []byte(cmdValues[ref.Var]), nil
}

func (r *cmdRig) reads() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.resolved) }

func (r *cmdRig) logged() string { r.mu.Lock(); defer r.mu.Unlock(); return r.logs.String() }

// inProject is a source with one project, whatever is asked.
func inProject(name string, toks ...config.StaticToken) CommandSource {
	return func(string, string) (string, []config.StaticToken, error) { return name, toks, nil }
}

func startCommand(t *testing.T, src CommandSource) *cmdRig {
	t.Helper()
	r := &cmdRig{root: shortDir(t), fails: map[string]error{}}
	log.SetOutput(writerFunc(func(p []byte) (int, error) { r.mu.Lock(); defer r.mu.Unlock(); return r.logs.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r.b, _, r.rec, r.now = setup(t, map[string]SessionView{"box-1": staticSession(cmdTokens()...), "host-1": hostSession()})
	r.b.SetResolver(r)
	if src != nil {
		r.b.SetCommandSource(src)
	}
	ep, err := Listen("linux", r.root, 0, proxyline.Key{})
	if err != nil {
		t.Fatal(err)
	}
	r.ep = ep
	if ep.Command == nil {
		t.Fatalf("no command listener: %s", r.logged())
	}
	srv := &http.Server{Handler: r.b.Handler(), BaseContext: BaseContext}
	t.Cleanup(func() { srv.Close(); ep.Boxes.Close(); ep.Hosts.Close() })
	serve := func(l net.Listener) { go srv.Serve(l) }
	serve(ep.Listener)
	serve(ep.Command)
	ep.Boxes.Start(serve)
	ep.Hosts.Start(serve)
	return r
}

func (r *cmdRig) sock() string { return filepath.Join(r.root, CommandSockRel) }

// sendTo does one request over the unix socket sock.
func sendTo(t *testing.T, sock, method, path, bearer, body string) (int, http.Header, string) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 10 * time.Second}
	req, err := http.NewRequest(method, "http://culibox"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func (r *cmdRig) ask(t *testing.T, names ...string) (int, string) {
	t.Helper()
	body, err := json.Marshal(CommandRequest{Cwd: "/srv/app", Names: names})
	if err != nil {
		t.Fatal(err)
	}
	code, _, text := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "", string(body))
	return code, text
}

// noValue fails when text holds one of the test values, raw or as JSON has it.
func noValue(t *testing.T, where, text string) {
	t.Helper()
	for _, v := range cmdValues {
		j, _ := json.Marshal(v)
		if strings.Contains(text, v) || strings.Contains(text, strings.Trim(string(j), `"`)) {
			t.Fatalf("%s holds a value", where)
		}
	}
}

// wantRefused checks a refusal: its status, its whole text, and that no value
// and no fetched row is in it.
func (r *cmdRig) wantRefused(t *testing.T, code int, body string, wantCode int, want string) {
	t.Helper()
	noValue(t, "the reply", body)
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil || code != wantCode || e.Error != want {
		t.Fatalf("%d %q, want %d %q", code, body, wantCode, want)
	}
}

func TestCommandTokensInTheOrderAsked(t *testing.T) {
	var gotName, gotCwd string
	r := startCommand(t, func(name, cwd string) (string, []config.StaticToken, error) {
		gotName, gotCwd = name, cwd
		return "marketing", cmdTokens(), nil
	})
	code, h, body := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "",
		`{"project":"marketing","cwd":"/srv/app","names":["telegram","openai","openrouter"]}`)
	if code != http.StatusOK || h.Get("Cache-Control") != "no-store" || h.Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, headers %v", code, h)
	}
	if gotName != "marketing" || gotCwd != "/srv/app" {
		t.Fatalf("the source was asked for %q in %q", gotName, gotCwd)
	}
	var got CommandReply
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	want := CommandReply{Project: "marketing", Tokens: []hosthelper.Token{
		{Value: cmdValues["CMD_TG"], Env: []string{"TELEGRAM_TOKEN"}, ConfigEnv: map[string]string{}},
		{Value: cmdValues["CMD_OA"], Env: []string{"OPENAI_API_KEY"}, ConfigEnv: map[string]string{"OPENAI_BASE_URL": "https://api.example.com"}},
		{Value: cmdValues["CMD_OR"], Env: []string{"OPENROUTER_API_KEY"}, ConfigEnv: map[string]string{}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("the reply is not the three tokens in the order asked, byte for byte")
	}
	for _, key := range []string{`"project":`, `"tokens":`, `"value":`, `"env":`, `"config_env":`} {
		if !strings.Contains(body, key) {
			t.Errorf("the reply has no %s", key)
		}
	}
	rows := r.rec.snapshot()
	if len(rows) != 3 {
		t.Fatalf("%d rows, want one per token", len(rows))
	}
	by := map[string]config.StaticToken{}
	for _, e := range cmdTokens() {
		by[e.Name] = e
	}
	for i, name := range []string{"telegram", "openai", "openrouter"} {
		want := Row{Time: *r.now, Profile: "marketing", Provider: ProviderStatic, Subject: name, Outcome: OutcomeFetched,
			ScopeHash: by[name].DefHash(), Tier: TierCommand}
		if rows[i] != want {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want)
		}
		j, _ := json.Marshal(rows[i])
		noValue(t, "a row", string(j))
	}
}

func TestCommandUnknownTokenGivesNothing(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	code, body := r.ask(t, "openai", "stripe")
	r.wantRefused(t, code, body, http.StatusForbidden, `marketing has no token "stripe"; it has openai, openrouter, telegram`)
	if n := r.reads(); n != 0 {
		t.Fatalf("%d values were read for a refused request", n)
	}
	rows := r.rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeDeniedScope || rows[0].Profile != "marketing" || rows[0].Subject != "stripe" ||
		rows[0].Tier != TierCommand || rows[0].Provider != ProviderStatic || rows[0].SessionID != "" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestCommandProjectWithoutTokens(t *testing.T) {
	r := startCommand(t, inProject("marketing"))
	code, body := r.ask(t, "openai")
	r.wantRefused(t, code, body, http.StatusForbidden, "marketing has no tokens; tick them in the project's Access")
	if rows := r.rec.snapshot(); len(rows) != 1 || rows[0].Outcome != OutcomeDeniedScope || rows[0].Profile != "marketing" {
		t.Fatalf("rows %+v", rows)
	}
}

// The source's own refusal is the reply, word for word. It is on the record when
// it is about a project, and there is nothing to record when it is about none.
func TestCommandSourceRefusal(t *testing.T) {
	const why = "x opens on Box, so its tokens are for its boxes. Set it to Host, or name a Host project with -project."
	r := startCommand(t, func(string, string) (string, []config.StaticToken, error) { return "x", nil, errors.New(why) })
	code, body := r.ask(t, "openai")
	r.wantRefused(t, code, body, http.StatusForbidden, why)
	rows := r.rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeDeniedScope || rows[0].Profile != "x" || rows[0].Subject != "openai" ||
		rows[0].Tier != TierCommand || rows[0].Error != why {
		t.Fatalf("rows %+v", rows)
	}

	none := startCommand(t, func(string, string) (string, []config.StaticToken, error) {
		return "", nil, errors.New("no project here")
	})
	code, body = none.ask(t, "openai")
	none.wantRefused(t, code, body, http.StatusForbidden, "no project here")
	if rows := none.rec.snapshot(); len(rows) != 0 {
		t.Fatalf("rows for no project: %+v", rows)
	}
}

// Refusals are written at most once a second for one project. Another project's
// must not disappear behind them.
func TestCommandRefusalsOfTwoProjectsAreTwoRows(t *testing.T) {
	r := startCommand(t, func(name, _ string) (string, []config.StaticToken, error) { return name, cmdTokens(), nil })
	for _, p := range []string{"a", "a", "b"} {
		code, _, body := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "", `{"project":"`+p+`","cwd":"/","names":["nope"]}`)
		r.wantRefused(t, code, body, http.StatusForbidden, p+` has no token "nope"; it has openai, openrouter, telegram`)
	}
	rows := r.rec.snapshot()
	if len(rows) != 2 || rows[0].Profile != "a" || rows[1].Profile != "b" {
		t.Fatalf("rows %+v, want one for a and one for b", rows)
	}
}

// All tokens or none: a row that cannot be written holds back also the value
// whose row was.
func TestCommandSecondRowFailsWithholdsAll(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	n := 0
	r.rec.onRow = func(Row) {
		if n++; n == 2 {
			r.rec.mu.Lock()
			r.rec.recErr = errors.New("disk full")
			r.rec.mu.Unlock()
		}
	}
	code, body := r.ask(t, "openai", "telegram", "openrouter")
	r.wantRefused(t, code, body, http.StatusServiceUnavailable, "CuliBox could not audit this token fetch, so it was not issued; retry shortly")
	if n != 2 {
		t.Fatalf("%d rows were tried, want it to stop at the one that failed", n)
	}
	if !strings.Contains(r.logged(), "disk full") {
		t.Fatalf("the failure is not in the log: %q", r.logged())
	}
	noValue(t, "the log", r.logged())
}

// Every value is read before the first row is written: a token that cannot be
// read leaves no "fetched" row for the ones before it.
func TestCommandOneUnreadableTokenGivesNothing(t *testing.T) {
	const why = `env var "CMD_TG" is not set in the CuliBox daemon's environment`
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	r.fails["CMD_TG"] = errors.New(why)
	code, body := r.ask(t, "openai", "telegram")
	r.wantRefused(t, code, body, http.StatusServiceUnavailable, "telegram: "+why)
	rows := r.rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeUnresolved || rows[0].Subject != "telegram" || rows[0].Error != why || rows[0].Tier != TierCommand {
		t.Fatalf("rows %+v", rows)
	}
}

func TestCommandLockedStore(t *testing.T) {
	const locked = "the store is locked; unlock it in CuliBox or run: culibox store unlock"
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	r.fails["CMD_TG"] = fmt.Errorf("store value telegram: %w", credref.ErrLocked)
	code, body := r.ask(t, "openai", "telegram")
	r.wantRefused(t, code, body, http.StatusServiceUnavailable, locked)
	rows := r.rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeStoreLocked || rows[0].Subject != "telegram" || rows[0].Profile != "marketing" ||
		rows[0].Error != locked || rows[0].Tier != TierCommand {
		t.Fatalf("rows %+v", rows)
	}
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	if len(r.b.storeLocked) != 0 {
		t.Fatalf("a session was flagged for a command: %v", r.b.storeLocked)
	}
}

// JSON has no way to hold a value that is not UTF-8: the command would get
// another one than was saved, and nobody would see why it is refused.
func TestCommandValueThatIsNotUTF8(t *testing.T) {
	const why = "its value is not UTF-8 text, so it cannot be passed on; save it again"
	r := startCommand(t, inProject("marketing", append(cmdTokens(), cmdToken("latin", "CMD_L1", "LATIN_TOKEN"))...))
	code, body := r.ask(t, "openai", "latin")
	r.wantRefused(t, code, body, http.StatusServiceUnavailable, "latin: "+why)
	rows := r.rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeUnresolved || rows[0].Subject != "latin" || rows[0].Error != why || rows[0].Tier != TierCommand {
		t.Fatalf("rows %+v", rows)
	}
}

// Nobody is left to give the tokens to, so no row says that they were given.
func TestCommandClientThatLeft(t *testing.T) {
	r := startCommand(t, nil)
	requests := make(chan context.Context, 1)
	l := listenCommand(shortDir(t), "linux")
	if l == nil {
		t.Fatal("no listener")
	}
	done := make(chan struct{})
	h := r.b.Handler()
	srv := &http.Server{BaseContext: BaseContext, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(done)
		requests <- req.Context()
		h.ServeHTTP(w, req)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	conn, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The client leaves while its project is looked for, and the server sees it.
	r.b.SetCommandSource(func(string, string) (string, []config.StaticToken, error) {
		ctx := <-requests
		conn.Close()
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Error("the server did not see that the client left")
		}
		return "marketing", cmdTokens(), nil
	})
	const body = `{"cwd":"/srv/app","names":["openai","telegram"]}`
	if _, err := fmt.Fprintf(conn, "POST /v1/command/tokens HTTP/1.1\r\nHost: culibox\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the request did not end")
	}
	if rows := r.rec.snapshot(); len(rows) != 0 {
		t.Fatalf("rows %+v for tokens that nobody got", rows)
	}
}

// A value can take longer to read than the server gives a reply: the Mac's
// Keychain waits for a click. The reply still arrives, whatever the user clicked:
// the tokens, which the record says were given, or the reason there are none.
func TestCommandSlowValueKeepsItsReply(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	l := listenCommand(shortDir(t), "linux")
	if l == nil {
		t.Fatal("no listener")
	}
	sock := l.Addr().String()
	const limit = 50 * time.Millisecond
	srv := &http.Server{Handler: r.b.Handler(), BaseContext: BaseContext, WriteTimeout: limit}
	r.b.SetResolver(resolverFunc(func(ref config.KeyRef) ([]byte, error) {
		time.Sleep(4 * limit)
		return r.Resolve(ref)
	}))
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	const body = `{"cwd":"/srv/app","names":["openai","telegram"]}`

	code, _, text := sendTo(t, sock, http.MethodPost, "/v1/command/tokens", "", body)
	var got CommandReply
	if err := json.Unmarshal([]byte(text), &got); err != nil || code != http.StatusOK || len(got.Tokens) != 2 || got.Tokens[1].Value != cmdValues["CMD_TG"] {
		t.Fatalf("status %d, %d tokens, %v", code, len(got.Tokens), err)
	}
	if rows := r.rec.snapshot(); len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}

	r.mu.Lock()
	r.fails["CMD_TG"] = &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "denied"}
	r.mu.Unlock()
	code, _, text = sendTo(t, sock, http.MethodPost, "/v1/command/tokens", "", body)
	r.wantRefused(t, code, text, http.StatusServiceUnavailable, commandUnavailableMsg(secretstore.KindAccess))
}

// A writer that has no deadline to set still gets the tokens.
func TestCommandReplyWithoutAWriteDeadline(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	req := httptest.NewRequest(http.MethodPost, "/v1/command/tokens", strings.NewReader(`{"cwd":"/srv/app","names":["openai"]}`))
	w := httptest.NewRecorder()
	r.b.Handler().ServeHTTP(w, req.WithContext(BaseContext(&commandListener{})))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), cmdValues["CMD_OA"]) {
		t.Fatalf("status %d", w.Code)
	}
}

// The reader is the user at a terminal, not a program in a box: the words say
// what the user does. The row keeps the whole reason, as for a session.
func TestCommandUnavailableStore(t *testing.T) {
	want := map[secretstore.UnavailableKind]string{
		secretstore.KindAccess:          "the store's key could not be read from the macOS Keychain; unlock the login keychain, or click Allow when macOS asks about CuliBox, then run the command again",
		secretstore.KindKeyLost:         "the store's key is lost, so its values cannot be read; run: culibox doctor",
		secretstore.KindStoreUnreadable: "CuliBox cannot read its store; run: culibox doctor",
	}
	if n := len(unavailableKinds()); n != len(want) {
		t.Fatalf("%d kinds, %d texts", n, len(want))
	}
	for _, ue := range unavailableKinds() {
		r := startCommand(t, inProject("marketing", cmdTokens()...))
		r.fails["CMD_OA"] = ue
		code, body := r.ask(t, "openai")
		r.wantRefused(t, code, body, http.StatusServiceUnavailable, want[ue.Kind])
		if rows := r.rec.snapshot(); len(rows) != 1 || rows[0].Outcome != OutcomeStoreUnavailable || rows[0].Profile != "marketing" ||
			rows[0].Tier != TierCommand || rows[0].Error != ue.Error() {
			t.Fatalf("rows %+v", rows)
		}
	}
}

func TestCommandSixtyTokensAMinute(t *testing.T) {
	const slow = "this would be more than 60 tokens from marketing in a minute; wait a minute and try again"
	r := startCommand(t, func(name, _ string) (string, []config.StaticToken, error) {
		if name == "" {
			name = "marketing"
		}
		return name, cmdTokens(), nil
	})
	for i := range 19 { // 57
		if code, _ := r.ask(t, "openai", "openrouter", "telegram"); code != http.StatusOK {
			t.Fatalf("request %d: status %d", i+1, code)
		}
	}
	if code, _ := r.ask(t, "openai"); code != http.StatusOK { // 58
		t.Fatalf("58th token: status %d", code)
	}
	// Three do not fit in the two that are left, and take neither.
	for range 5 {
		code, body := r.ask(t, "openai", "openrouter", "telegram")
		r.wantRefused(t, code, body, http.StatusTooManyRequests, slow)
	}
	if code, _ := r.ask(t, "openai", "telegram"); code != http.StatusOK { // 60
		t.Fatalf("59th and 60th token: status %d; a refused request used the window up", code)
	}
	r.rec.reset()
	reads := r.reads()
	*r.now = r.now.Add(2 * time.Second) // past the throttle of the refusal rows
	code, body := r.ask(t, "openai")
	r.wantRefused(t, code, body, http.StatusTooManyRequests, slow)
	if r.reads() != reads {
		t.Fatal("a value was read past the limit")
	}
	rows := r.rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeRateLimited || rows[0].Profile != "marketing" || rows[0].Subject != "openai" || rows[0].Tier != TierCommand {
		t.Fatalf("rows %+v", rows)
	}
	// Per project, and per minute.
	if code, _, _ := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "", `{"project":"other","cwd":"/","names":["openai"]}`); code != http.StatusOK {
		t.Fatalf("another project: status %d", code)
	}
	*r.now = r.now.Add(time.Minute)
	if code, _ := r.ask(t, "openai"); code != http.StatusOK {
		t.Fatalf("a minute later: status %d", code)
	}
}

func TestCommandBadRequests(t *testing.T) {
	asked := false
	r := startCommand(t, func(string, string) (string, []config.StaticToken, error) {
		asked = true
		return "marketing", cmdTokens(), nil
	})
	names := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(`"t%d"`, i))
		}
		return strings.Join(out, ",")
	}
	for what, body := range map[string]string{
		"nothing":              ``,
		"not JSON":             `openai`,
		"null":                 `null`,
		"no names":             `{"cwd":"/srv/app"}`,
		"an empty list":        `{"cwd":"/srv/app","names":[]}`,
		"17 names":             `{"cwd":"/srv/app","names":[` + names(17) + `]}`,
		"a name twice":         `{"cwd":"/srv/app","names":["openai","telegram","openai"]}`,
		"a name with a space":  `{"cwd":"/srv/app","names":["open ai"]}`,
		"an empty name":        `{"cwd":"/srv/app","names":[""]}`,
		"no folder":            `{"names":["openai"]}`,
		"a relative folder":    `{"cwd":"srv/app","names":["openai"]}`,
		"a field nobody knows": `{"cwd":"/srv/app","names":["openai"],"projct":"other"}`,
		"two objects":          `{"cwd":"/srv/app","names":["openai"]}{}`,
		"too long":             `{"cwd":"/` + strings.Repeat("a", maxCommandBody) + `","names":["openai"]}`,
	} {
		code, _, reply := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "", body)
		if code != http.StatusBadRequest || strings.TrimSpace(reply) != `{"error":"expected {\"cwd\":\"...\",\"names\":[\"...\"]}"}` {
			t.Errorf("%s: %d %s", what, code, reply)
		}
	}
	if asked || r.reads() != 0 || len(r.rec.snapshot()) != 0 {
		t.Fatalf("a bad request went on: source asked %v, %d reads, rows %+v", asked, r.reads(), r.rec.snapshot())
	}
	// 16 names are not too many (they are refused for what they are), and a
	// project by name needs no folder.
	if code, _, _ := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "", `{"cwd":"/srv/app","names":[`+names(16)+`]}`); code != http.StatusForbidden {
		t.Errorf("16 names: status %d", code)
	}
	if code, _, _ := sendTo(t, r.sock(), http.MethodPost, "/v1/command/tokens", "", `{"project":"marketing","cwd":"","names":["openai"]}`); code != http.StatusOK {
		t.Errorf("a named project without a folder: status %d", code)
	}
	if code, _, _ := sendTo(t, r.sock(), http.MethodGet, "/v1/command/tokens", "", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d", code)
	}
}

// Before the projects are loaded nobody can say whose folder it is.
func TestCommandBeforeTheProjectsAreKnown(t *testing.T) {
	r := startCommand(t, nil)
	code, body := r.ask(t, "openai")
	r.wantRefused(t, code, body, http.StatusServiceUnavailable, "CuliBox is still starting; try again in a moment")
	r.b.SetCommandSource(inProject("marketing", cmdTokens()...)) // while it serves
	if code, _ := r.ask(t, "openai"); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
}

// The command's socket serves the command's path and nothing else, also not to a
// caller that holds a session's token.
func TestCommandSocketServesNothingElse(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	for _, path := range []string{"/v1/static/token", "/v1/credentials", "/v1/github/token", "/v1/aws/window", "/v1/mcp/linear", "/",
		"/v1/command", "/v1/command/tokens/", "//v1/command/tokens", "/v1/command/../static/token"} {
		for _, tok := range []string{"", tokA("box-1"), tokA("host-1")} {
			code, _, body := sendTo(t, r.sock(), http.MethodPost, path, tok, `{"name":"openai"}`)
			noValue(t, path, body)
			if code != http.StatusNotFound {
				t.Errorf("%s: status %d", path, code)
			}
		}
	}
	if r.reads() != 0 || len(r.rec.snapshot()) != 0 {
		t.Fatalf("%d reads, rows %+v", r.reads(), r.rec.snapshot())
	}
}

// The command's path is refused on every socket that is not the command's.
func TestCommandPathOnEveryOtherListener(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	m, err := r.ep.Boxes.Acquire(testBox)
	if err != nil {
		t.Fatal(err)
	}
	hostDir, err := r.ep.Hosts.Acquire("host-1")
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"cwd":"/srv/app","names":["openai"]}`
	for _, tc := range []struct {
		what, sock, tok string
		code            int
	}{
		{"a box's socket", filepath.Join(m.Host, boxSockName), tokA("box-1"), http.StatusNotFound},
		{"a Host session's socket", filepath.Join(hostDir, hostSockName), tokA("host-1"), http.StatusNotFound},
		{"the shared socket", filepath.Join(r.root, sharedRel, sharedSockName), tokA("box-1"), http.StatusForbidden},
	} {
		code, _, reply := sendTo(t, tc.sock, http.MethodPost, "/v1/command/tokens", tc.tok, body)
		noValue(t, tc.what, reply)
		if code != tc.code {
			t.Errorf("%s: status %d, want %d", tc.what, code, tc.code)
		}
	}
	// A listener with no presenter: the Mac's TCP one.
	w := httptest.NewRecorder()
	r.b.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/command/tokens", strings.NewReader(body)))
	noValue(t, "a plain listener", w.Body.String())
	if w.Code != http.StatusNotFound {
		t.Errorf("a plain listener: status %d", w.Code)
	}
	if r.reads() != 0 {
		t.Fatalf("%d values were read", r.reads())
	}
}

func TestCommandPresenter(t *testing.T) {
	ctx := BaseContext(&commandListener{})
	if !fromCommand(ctx) {
		t.Error("the command listener's requests are not the command's")
	}
	if b, h, shared := presenterOf(ctx); b != "" || h != "" || shared {
		t.Errorf("presenterOf = %q %q %v: a command is no box, no session and not the shared socket", b, h, shared)
	}
	for _, l := range []net.Listener{&boxListener{box: bx}, &hostListener{sid: "s"}, &sharedListener{}, &net.TCPListener{}} {
		if fromCommand(BaseContext(l)) {
			t.Errorf("%T: its requests read as the command's", l)
		}
	}
}

func TestCommandSocketFiles(t *testing.T) {
	r := startCommand(t, nil)
	if CommandSockRel != "broker/cli/s" {
		t.Fatalf("CommandSockRel = %q", CommandSockRel)
	}
	fi, err := os.Lstat(r.sock())
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket: %v %v", fi, err)
	}
	if fi, err := os.Lstat(filepath.Dir(r.sock())); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder: %v %v", fi, err)
	}
	r.ep.Command.Close()
	if _, err := os.Lstat(r.sock()); !os.IsNotExist(err) {
		t.Fatalf("a closed socket stays: %v", err)
	}
}

// A link planted where the socket's folder goes is not followed. The broker runs
// on without the command, and says so.
func TestCommandSocketRefusesAPlantedSymlink(t *testing.T) {
	var mu sync.Mutex
	var logs bytes.Buffer
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logs.Write(p) }))
	defer log.SetOutput(os.Stderr)
	root, elsewhere := shortDir(t), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "broker"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "broker", "cli")); err != nil {
		t.Fatal(err)
	}
	ep, err := Listen("linux", root, 0, proxyline.Key{})
	if err != nil {
		t.Fatalf("the broker did not start: %v", err)
	}
	defer ep.Listener.Close()
	if ep.Command != nil {
		t.Fatal("a listener behind a planted link")
	}
	if ep.Boxes == nil || ep.Hosts == nil {
		t.Fatal("the other sockets are gone with the command's")
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Fatalf("something was created through the link: %v", ents)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(logs.String(), "culibox env") || !strings.Contains(logs.String(), "broker/cli") {
		t.Fatalf("log = %q", logs.String())
	}
}

// The path cap is the OS's, as for a Host socket.
func TestCommandSocketPathCapPerOS(t *testing.T) {
	root := rootOfLen(t, 104-len("/"+CommandSockRel))
	if l := listenCommand(root, "darwin"); l != nil {
		l.Close()
		t.Fatal("a 104 byte path was accepted for darwin")
	}
	if l := listenCommand(rootOfLen(t, 103-len("/"+CommandSockRel)), "darwin"); l == nil {
		t.Fatal("a 103 byte path was refused for darwin")
	} else {
		l.Close()
	}
}

func TestCommandSocketCapsConnections(t *testing.T) {
	root := shortDir(t)
	l := listenCommand(root, "linux")
	if l == nil {
		t.Fatal("no listener")
	}
	t.Cleanup(func() { l.Close() })
	(&serveLog{}).serve(l)
	sock := filepath.Join(root, CommandSockRel)
	capHolds(t, sock, holdConns(t, sock, maxSockConns), "")
}

// No way through the handler puts a value in the log or in a row.
func TestCommandValueNeverLogged(t *testing.T) {
	r := startCommand(t, inProject("marketing", cmdTokens()...))
	r.ask(t, "openai", "telegram") // given
	r.ask(t, "openai", "nope")     // unknown
	r.rec.mu.Lock()
	r.rec.recErr = errors.New("disk full")
	r.rec.mu.Unlock()
	r.ask(t, "openai", "telegram") // not on the record
	r.rec.mu.Lock()
	r.rec.recErr = nil
	r.rec.mu.Unlock()
	r.mu.Lock()
	r.fails["CMD_TG"] = credref.ErrLocked
	r.mu.Unlock()
	r.ask(t, "openai", "telegram") // locked
	if r.logged() == "" {
		t.Fatal("expected the audit failure in the log")
	}
	noValue(t, "the log", r.logged())
	for _, row := range r.rec.snapshot() {
		j, _ := json.Marshal(row)
		noValue(t, "a row", string(j))
	}
}

// Nothing a box start or an app's step mounts from the broker is the command's
// folder, lies in it, or holds it.
func TestCommandSocketIsInNoBox(t *testing.T) {
	r := startCommand(t, nil)
	h := Hooks{B: r.b, StateRoot: r.root, EP: r.ep}
	mounts, _, err := h.BoxFor(allKinds(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{testBox, box.StepNamePrefix + "0123456789abcdef"} {
		ms, err := h.AcquireBox(name)
		if err != nil {
			t.Fatal(err)
		}
		mounts = append(mounts, ms...)
	}
	if len(mounts) != 3 {
		t.Fatalf("mounts %+v: this test no longer sees every one", mounts)
	}
	cli := filepath.Dir(r.sock())
	for _, m := range mounts {
		if box.Within(cli, m.Host, true) || box.Within(m.Host, cli, true) {
			t.Errorf("a box mounts %s, which reaches the command's socket", m.Host)
		}
	}
}
