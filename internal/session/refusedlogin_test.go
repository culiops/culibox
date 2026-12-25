package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/launcher"
)

// refusedRecord is the assistant record Claude Code 2.1.354 writes for a 401, at
// the given time ("" = none).
func refusedRecord(at time.Time) string {
	ts := ""
	if !at.IsZero() {
		ts = `"timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `",`
	}
	return `{"type":"assistant",` + ts + `"error":"authentication_failed","isApiErrorMessage":true,"apiErrorStatus":401,"apiErrorType":"authentication_error",` +
		`"message":{"id":"m1","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"Please run /login · API Error: 401 OAuth access token has expired. Re-authenticate to continue."}]}}` + "\n"
}

func TestPeekLoginRefused(t *testing.T) {
	created := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	after, before := refusedRecord(created.Add(time.Minute)), refusedRecord(created.Add(-time.Minute))
	user := `{"type":"user","message":{"role":"user","content":"hello"}}` + "\n"
	book := `{"type":"last-prompt"}` + "\n" + `{"type":"cost-state"}` + "\n"
	command := `{"type":"system","subtype":"local_command","content":"<local-command-stdout>Login successful</local-command-stdout>"}` + "\n"
	// The records of the other ways a sign-in is refused, measured on 2.1.354.
	noStatus := func(words string) string {
		return strings.NewReplacer(`"apiErrorStatus":401`, `"apiErrorStatus":null`, `Please run /login · API Error: 401 OAuth access token has expired. Re-authenticate to continue.`, words).Replace(after)
	}
	forbidden := func(words string) string {
		return strings.NewReplacer(`"apiErrorStatus":401`, `"apiErrorStatus":403`, `Please run /login · API Error: 401 OAuth access token has expired. Re-authenticate to continue.`, words).Replace(after)
	}
	for name, tc := range map[string]struct {
		tail string
		want string
	}{
		"the last thing":                            {user + after, loginExpired},
		"then only bookkeeping":                     {user + after + book, loginExpired},
		"then another system record":                {after + `{"type":"system","subtype":"turn_duration"}` + "\n", loginExpired},
		"no timestamp":                              {refusedRecord(time.Time{}), loginExpired},
		"from the run before":                       {user + before, ""},
		"the person wrote again":                    {after + user, ""},
		"a slash command since":                     {after + command, ""},
		"an older one, as a message":                {after + `{"type":"user","message":{"role":"user","content":"<command-name>/login</command-name>"}}` + "\n", ""},
		"answered since":                            {after + `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}` + "\n", ""},
		"another API error":                         {strings.NewReplacer("authentication_failed", "rate_limit", "401", "429").Replace(after), ""},
		"a login that was revoked":                  {forbidden("API Error: 403 OAuth token has been revoked. Please obtain a new token"), loginRefused},
		"a login that was revoked, with -p":         {forbidden("Failed to authenticate: OAuth token revoked. Log in again."), loginRefused},
		"a model the account does not have":         {forbidden("API Error: 403 Your account does not have access to this model"), ""},
		"an API key":                                {strings.Replace(after, "Please run /login · API Error: 401 OAuth access token has expired. Re-authenticate to continue.", "Invalid API key · Fix external API key", 1), loginKey},
		"it could not be renewed, in the terminal":  {noStatus("Login expired · Please run /login"), loginExpired},
		"it could not be renewed, with -p":          {noStatus("Failed to authenticate: OAuth session expired and could not be refreshed"), loginExpired},
		"nobody signed in":                          {noStatus("Not logged in · Please run /login"), loginNone},
		"the service was not reached for a renewal": {strings.Replace(noStatus("API Error: Connection refused"), "authentication_failed", "server_error", 1), ""},
		"the words alone, by a model":               {`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Please run /login · API Error: 401"}]}}` + "\n", ""},
		"the fields, by a user":                     {strings.Replace(after, `"role":"assistant"`, `"role":"user"`, 1), ""},
	} {
		if p, _ := parsePeekTailCut([]byte(tc.tail), false, created); p.LoginRefused != tc.want {
			t.Errorf("%s: LoginRefused %q, want %q", name, p.LoginRefused, tc.want)
		}
	}
}

func TestApplyLoginNeed(t *testing.T) {
	for _, c := range []struct {
		need   string
		exited bool
		want   string
	}{
		{"", false, "login"}, {"turn", false, "login"}, {"sso", false, "login"}, {"store_locked", false, "login"},
		{"ask", false, "ask"}, {"turn", true, "turn"},
	} {
		in := Info{Need: c.need, Exited: c.exited}
		applyLoginNeed(&in, loginExpired, loginCard{saved: savedTokenReady})
		if in.Need != c.want || (in.SavedToken != "") != (c.want == "login") || (in.LoginRefused != "") != (c.want == "login") {
			t.Errorf("%q exited %v: %q %q", c.need, c.exited, in.Need, in.SavedToken)
		}
	}
}

// signInLauncher is a launcher of a default account, as far as this file asks it.
type signInLauncher struct {
	*ctlLauncher
	buildErr error
	names    launcher.SpawnEnvNames // of the next start
	saved    error
	hang     chan struct{} // the saved token's source answers once it is closed
	unread   error         // the saved token cannot be read when a session starts
	asideErr error
	asides   []launcher.SignIn

	mu    sync.Mutex
	in    launcher.SignIn // which one the machine has now
	asked int
	hook  func() // runs while the agent is asked
	reads int    // of the saved token
	specs []launcher.SpawnSpec

	checks []*launcher.LoginCheck // of each build
}

// signIn puts another sign-in on the machine.
func (l *signInLauncher) signIn(in launcher.SignIn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.in = in
}

func (l *signInLauncher) SignIn(spec launcher.SpawnSpec) launcher.SignIn {
	l.mu.Lock()
	l.asked++
	l.specs = append(l.specs, spec)
	hook := l.hook
	l.mu.Unlock()
	if hook != nil {
		hook()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	in := l.in
	in.Scope = "how " + spec.Agent + " asks"
	return in
}

func (l *signInLauncher) AccountFor(launcher.SpawnSpec) (account.Resolved, error) {
	return account.DefaultResolved("/d/.claude"), nil
}

func (l *signInLauncher) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	l.checks = append(l.checks, spec.LoginCheck)
	if l.buildErr != nil {
		return nil, nil, l.names, l.buildErr
	}
	argv, env, err := l.ctlLauncher.Build(spec)
	return argv, env, l.names, err
}

func (l *signInLauncher) SavedToken() error {
	l.mu.Lock()
	l.reads++
	err, hang := l.saved, l.hang
	l.mu.Unlock()
	if hang != nil {
		<-hang
	}
	return err
}

func (l *signInLauncher) counts() (asked, reads int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked, l.reads
}

func (l *signInLauncher) SetLoginAside(in launcher.SignIn) error {
	if l.asideErr != nil {
		return l.asideErr
	}
	l.asides = append(l.asides, in)
	if l.unread == nil {
		l.names = launcher.SpawnEnvNames{AccountToken: true} // what the real one answers from here on
	}
	return nil
}

var (
	oldLogin = launcher.SignIn{Login: launcher.HostLoginUsable, Mark: "old"}
	newLogin = launcher.SignIn{Login: launcher.HostLoginUsable, Mark: "new"}
)

// signInRig is a live Host session on this machine's own sign-in, bound to a
// conversation the test writes.
type signInRig struct {
	m     *Manager
	l     *signInLauncher
	s     *Session
	audit *fakeSpawnAudit
	path  string // the sidecar
	tx    string // the transcript
}

func newSignInRig(t *testing.T, names launcher.SpawnEnvNames) *signInRig {
	t.Helper()
	l := &signInLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/claude"}, names: names, in: oldLogin}
	m := NewManager(l, nil, 1<<16, time.Minute)
	r := &signInRig{m: m, l: l, audit: &fakeSpawnAudit{}, path: filepath.Join(t.TempDir(), "sessions.json")}
	if err := m.SetSidecarPath(r.path); err != nil {
		t.Fatal(err)
	}
	m.SetSpawnAudit(r.audit)
	m.home = t.TempDir()
	cwd := t.TempDir()
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Name: "api", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, i := range m.List() {
			_ = m.Kill(i.ID)
		}
	})
	m.noteClaudeSessionID(s, s.ID, "abcd-1234")
	r.s = s
	dir := filepath.Join(m.home, ".claude", "projects", projectSlug(cwd))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.tx = filepath.Join(dir, "abcd-1234.jsonl")
	r.write(t, refusedRecord(time.Now().Add(time.Second)))
	return r
}

func (r *signInRig) write(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(r.tx, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *signInRig) info(t *testing.T, id string) Info {
	t.Helper()
	for _, i := range r.m.List() {
		if i.ID == id {
			return i
		}
	}
	t.Fatalf("%s is not listed", id)
	return Info{}
}

// cardTimes lowers how long the list keeps its answers, for one test.
func cardTimes(t *testing.T, fresh, slow, retry time.Duration) {
	t.Helper()
	f, s, r := savedTokenFresh, savedTokenSlow, signInRetry
	savedTokenFresh, savedTokenSlow, signInRetry = fresh, slow, retry
	t.Cleanup(func() { savedTokenFresh, savedTokenSlow, signInRetry = f, s, r })
}

// card lists until id's card says saved.
func (r *signInRig) card(t *testing.T, id, saved string) Info {
	t.Helper()
	for i := 0; ; i++ {
		in := r.info(t, id)
		if in.Need == "login" && in.SavedToken == saved {
			return in
		}
		if in.Need != "login" || i > 300 {
			t.Fatalf("need %q, saved token %q; want %q", in.Need, in.SavedToken, saved)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestListLoginNeed(t *testing.T) {
	cardTimes(t, time.Millisecond, time.Minute, time.Minute)
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	if in := r.info(t, r.s.ID); in.Need != "login" || in.SavedToken != "checking" || in.LoginRefused != "expired" {
		t.Errorf("before anything is known: need %q, saved token %q, %q", in.Need, in.SavedToken, in.LoginRefused)
	}
	for _, c := range []struct {
		saved error
		want  string
	}{{nil, "saved"}, {launcher.ErrStoreLocked, "locked"}, {launcher.ErrAccountNoToken, "none"}, {errors.New("x"), "none"}} {
		r.l.mu.Lock()
		r.l.saved = c.saved
		r.l.mu.Unlock()
		if in := r.card(t, r.s.ID, c.want); in.Attention != "block" || in.LoginOther != nil {
			t.Errorf("%v: %+v", c.saved, in)
		}
	}
	// It goes away by itself.
	r.write(t, refusedRecord(time.Now().Add(time.Second))+`{"type":"user","message":{"role":"user","content":"hello again"}}`+"\n")
	if in := r.info(t, r.s.ID); in.Need == "login" || in.SavedToken != "" || in.LoginRefused != "" {
		t.Errorf("after a message: need %q, saved token %q, %q", in.Need, in.SavedToken, in.LoginRefused)
	}
	if md := sidecarEntry(t, r.path, r.s.ID); md.HostSignIn != "own" {
		t.Errorf("recorded as %q", md.HostSignIn)
	}
}

func TestListLoginNeedOnTheSavedToken(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{AccountToken: true})
	r.card(t, r.s.ID, "refused")
	if _, reads := r.l.counts(); reads != 0 {
		t.Fatalf("the saved token was read %d times: it is what was refused", reads)
	}
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrLoginNotRefused) {
		t.Fatalf("the token was refused, and is offered again: %v", err)
	}
}

// A session with a credential of its own (a project's key, its own config folder)
// has nothing to do with this machine's sign-in.
func TestListNoLoginNeedForAnotherCredential(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{})
	if in := r.info(t, r.s.ID); in.Need == "login" {
		t.Fatalf("need %q", in.Need)
	}
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrLoginNotRefused) {
		t.Fatal(err)
	}
}

// What was refused is not the login: the card names it, and the saved token is not
// blamed, offered or used.
func TestListLoginNeedOfAnotherSignIn(t *testing.T) {
	key := launcher.OtherSignIn{Kind: launcher.OtherKey, Name: "ANTHROPIC_API_KEY", Where: "~/.claude/settings.json"}
	route := launcher.OtherSignIn{Kind: launcher.OtherRoute, Name: "ANTHROPIC_BASE_URL", Where: "~/.claude/settings.json"}
	for name, c := range map[string]struct {
		names launcher.SpawnEnvNames
		in    launcher.SignIn
		want  string
	}{
		"a key":                      {launcher.SpawnEnvNames{OwnLogin: true}, launcher.SignIn{Login: launcher.HostLoginUsable, Mark: "k", Other: key}, "other"},
		"a key, over the token":      {launcher.SpawnEnvNames{AccountToken: true}, launcher.SignIn{Login: launcher.HostLoginUsable, Mark: "k", Other: key}, "other"},
		"another address":            {launcher.SpawnEnvNames{OwnLogin: true}, launcher.SignIn{Login: launcher.HostLoginUsable, Mark: "k", Other: route}, "other"},
		"another address, no login":  {launcher.SpawnEnvNames{OwnLogin: true}, launcher.SignIn{Login: launcher.HostLoginEnded, Other: route}, "other"},
		"a key, the agent is silent": {launcher.SpawnEnvNames{OwnLogin: true}, launcher.SignIn{Login: launcher.HostLoginUnknown, Other: key}, "other"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSignInRig(t, c.names)
			r.l.signIn(c.in)
			if in := r.card(t, r.s.ID, c.want); in.LoginOther == nil || *in.LoginOther != c.in.Other {
				t.Fatalf("names %+v, want %+v", in.LoginOther, c.in.Other)
			}
			_, _, err := r.m.UseSavedToken(r.s.ID, "")
			if want := map[bool]error{true: launcher.ErrOtherSignIn, false: ErrLoginNotRefused}[c.names.OwnLogin]; !errors.Is(err, want) {
				t.Fatalf("err %v, want %v", err, want)
			}
			if in := r.info(t, r.s.ID); in.Exited || len(r.l.asides)+len(r.audit.asides) != 0 {
				t.Fatalf("exited %v, set aside %+v, audited %+v", in.Exited, r.l.asides, r.audit.asides)
			}
			if got := r.l.specs[0]; got.Agent != "claude" || got.Cwd != r.s.Cwd {
				t.Fatalf("asked for %+v", got)
			}
		})
	}
}

// The agent did not say which sign-in there is: nothing is offered in its place, and
// it is asked again later.
func TestListLoginNeedWithoutAnAnswer(t *testing.T) {
	cardTimes(t, time.Millisecond, time.Minute, 300*time.Millisecond)
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.l.signIn(launcher.SignIn{Login: launcher.HostLoginUnknown})
	r.card(t, r.s.ID, "unknown")
	if asked, _ := r.l.counts(); asked != 1 {
		t.Fatalf("asked %d times at once", asked)
	}
	r.l.signIn(oldLogin)
	r.card(t, r.s.ID, "saved")
}

// The list runs every second. However many sessions were refused it reads the saved
// token once in a while, never waits for it, and not at all for ended ones.
func TestListNeverWaitsForTheSavedToken(t *testing.T) {
	cardTimes(t, time.Minute, 200*time.Millisecond, time.Minute)
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.l.hang = make(chan struct{})
	ids := []string{r.s.ID}
	for _, conv := range []string{"abcd-2", "abcd-3"} {
		s, err := r.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: r.s.Cwd})
		if err != nil {
			t.Fatal(err)
		}
		r.m.noteClaudeSessionID(s, s.ID, conv)
		if err := os.WriteFile(filepath.Join(filepath.Dir(r.tx), conv+".jsonl"), []byte(refusedRecord(time.Now().Add(time.Second))), 0o600); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	began := time.Now()
	for range 5 {
		for _, id := range ids {
			r.info(t, id)
		}
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("15 lists took %s", d)
	}
	for _, id := range ids { // a source that does not answer is one that cannot be used
		r.card(t, id, "none")
	}
	if _, reads := r.l.counts(); reads != 1 {
		t.Fatalf("read %d times for %d sessions", reads, len(ids))
	}
	close(r.l.hang)
	for _, id := range ids {
		r.card(t, id, "saved")
	}
	if _, reads := r.l.counts(); reads != 1 {
		t.Fatalf("read %d times", reads)
	}
}

func TestListAsksNothingForAnEndedRow(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	_ = r.s.signal(9)
	waitStatus(t, r.s, statusExited, 5*time.Second)
	for range 3 {
		if in := r.info(t, r.s.ID); in.Need == "login" || in.SavedToken != "" || in.LoginRefused != "" {
			t.Fatalf("%+v", in)
		}
	}
	if asked, reads := r.l.counts(); asked+reads != 0 {
		t.Fatalf("asked %d, read %d", asked, reads)
	}
}

func TestUseSavedToken(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	shell, err := r.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: r.s.Cwd, ParentID: r.s.ID})
	if err != nil {
		t.Fatal(err)
	}
	ns, signedIn, err := r.m.UseSavedToken(r.s.ID, "bearer")
	if err != nil || signedIn != "token" {
		t.Fatal(signedIn, err)
	}
	if got := r.l.last(); got.Resume != "abcd-1234" || got.Name != "api" || got.Cwd != r.s.Cwd || got.Actor != "bearer" {
		t.Fatalf("restarted as %+v", got)
	}
	aside := oldLogin
	aside.Scope = "how claude asks"
	if _, ok := r.m.Get(r.s.ID); ok || !slices.Equal(r.l.asides, []launcher.SignIn{aside}) {
		t.Fatalf("the old row is listed: %v; set aside %+v", ok, r.l.asides)
	}
	if err := r.s.signal(0); err == nil {
		t.Fatal("the old agent still runs: two of them on one conversation")
	}
	if want := []LoginAsideRecord{{SessionID: r.s.ID, Profile: "claude", Actor: "bearer"}}; !slices.Equal(r.audit.asides, want) {
		t.Fatalf("audit %+v", r.audit.asides)
	}
	// The refusal in the conversation is from the run before.
	r.write(t, refusedRecord(ns.Created.Add(-time.Second)))
	if in := r.info(t, ns.ID); in.Need == "login" {
		t.Fatalf("the new session shows the old refusal")
	}
	if md := sidecarEntry(t, r.path, ns.ID); md.HostSignIn != "token" {
		t.Fatalf("the new session is recorded on %q", md.HostSignIn)
	}
	if got := r.info(t, shell.ID); got.ParentID != ns.ID || got.Exited {
		t.Fatalf("the shell beside it: parent %q, exited %v", got.ParentID, got.Exited)
	}
}

// A login that has ended is not set aside: the token stands in for it by itself.
func TestUseSavedTokenOfAnEndedLogin(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.l.signIn(launcher.SignIn{Login: launcher.HostLoginEnded})
	r.asksOnce(t, 1)
	r.l.names = launcher.SpawnEnvNames{AccountToken: true} // what the real one answers for it
	ns, signedIn, err := r.m.UseSavedToken(r.s.ID, "")
	if err != nil || signedIn != "token" || ns.hostSignIn != hostSignInToken {
		t.Fatalf("%q, %v", signedIn, err)
	}
	if len(r.l.asides)+len(r.audit.asides) != 0 {
		t.Fatalf("set aside %+v, audited %+v", r.l.asides, r.audit.asides)
	}
}

// The place the token is kept in does not answer (a keychain that waits for the
// person): the press ends all the same, and the next one is not in its way.
func TestUseSavedTokenWhenItsPlaceHangs(t *testing.T) {
	cardTimes(t, time.Minute, 200*time.Millisecond, time.Minute)
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	hang := make(chan struct{})
	r.l.hang = hang
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrSavedTokenSlow) {
		t.Fatal(err)
	}
	if in := r.info(t, r.s.ID); in.Exited || len(r.l.asides)+len(r.audit.asides) != 0 {
		t.Fatalf("exited %v, set aside %+v", in.Exited, r.l.asides)
	}
	close(hang)
	if _, signedIn, err := r.m.UseSavedToken(r.s.ID, ""); err != nil || signedIn != "token" {
		t.Fatalf("%q, %v", signedIn, err)
	}
}

// Each question to the agent starts a process of it: sessions that are refused
// together ask one after the other.
func TestRefusedSignInsAreAskedOneAtATime(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	var mu sync.Mutex
	now, most := 0, 0
	r.l.hook = func() {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
	}
	ids := []string{r.s.ID}
	for _, conv := range []string{"abcd-2", "abcd-3"} {
		s, err := r.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: r.s.Cwd})
		if err != nil {
			t.Fatal(err)
		}
		r.m.noteClaudeSessionID(s, s.ID, conv)
		if err := os.WriteFile(filepath.Join(filepath.Dir(r.tx), conv+".jsonl"), []byte(refusedRecord(time.Now().Add(time.Second))), 0o600); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	for _, id := range ids {
		r.card(t, id, "saved")
	}
	mu.Lock()
	defer mu.Unlock()
	if asked, _ := r.l.counts(); most != 1 || asked != len(ids) {
		t.Fatalf("%d at once, asked %d times", most, asked)
	}
}

// Whatever says no, says it before anything changes: the agent runs on.
func TestUseSavedTokenRefusals(t *testing.T) {
	boom := errors.New("boom")
	wrote := func(r *signInRig, t *testing.T) {
		r.write(t, `{"type":"user","message":{"role":"user","content":"x"}}`+"\n")
	}
	for name, c := range map[string]struct {
		set    func(r *signInRig, t *testing.T)
		want   error
		audits int
	}{
		"store locked":  {func(r *signInRig, _ *testing.T) { r.l.saved = launcher.ErrStoreLocked }, launcher.ErrStoreLocked, 0},
		"no token":      {func(r *signInRig, _ *testing.T) { r.l.saved = launcher.ErrAccountNoToken }, launcher.ErrAccountNoToken, 0},
		"no audit":      {func(r *signInRig, _ *testing.T) { r.audit.asideErr = boom }, ErrLoginAsideAudit, 0},
		"no auditor":    {func(r *signInRig, _ *testing.T) { r.m.SetSpawnAudit(nil) }, ErrLoginAsideAudit, 0},
		"login unknown": {func(r *signInRig, _ *testing.T) { r.l.signIn(launcher.SignIn{Login: launcher.HostLoginUnknown}) }, launcher.ErrLoginUnknown, 0},
		"not saved":     {func(r *signInRig, _ *testing.T) { r.l.asideErr = boom }, boom, 1},
		"an API key": {func(r *signInRig, _ *testing.T) {
			in := oldLogin
			in.Other = launcher.OtherSignIn{Kind: launcher.OtherKey}
			r.l.signIn(in)
			r.l.saved = launcher.ErrStoreLocked // unlocking it would not help
		}, launcher.ErrOtherSignIn, 0},
		"it goes on": {wrote, ErrLoginNotRefused, 0},
		"it goes on while the agent is asked": {func(r *signInRig, t *testing.T) {
			r.l.hook = func() { wrote(r, t) }
		}, ErrLoginNotRefused, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
			c.set(r, t)
			if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, c.want) {
				t.Fatalf("err %v, want %v", err, c.want)
			}
			if in := r.info(t, r.s.ID); in.Exited || len(r.l.asides) != 0 || len(r.audit.asides) != c.audits {
				t.Fatalf("exited %v, set aside %+v, audited %d", in.Exited, r.l.asides, len(r.audit.asides))
			}
		})
	}
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	if _, _, err := r.m.UseSavedToken("nobody", ""); !errors.Is(err, ErrNoSession) {
		t.Fatal(err)
	}
	_ = r.s.signal(9)
	waitStatus(t, r.s, statusExited, 5*time.Second)
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrNotLive) {
		t.Fatalf("ended: %v", err)
	}
}

// asksOnce lists the sessions until the machine's sign-in was asked for n times.
func (r *signInRig) asksOnce(t *testing.T, n int) {
	t.Helper()
	for i := 0; ; i++ {
		_ = r.m.List()
		r.s.mu.Lock()
		known := r.s.refused != nil && !r.s.refused.at.IsZero()
		r.s.mu.Unlock()
		r.l.mu.Lock()
		asked := r.l.asked
		r.l.mu.Unlock()
		if asked == n && known {
			return
		}
		if asked > n || i > 200 {
			t.Fatalf("asked %d times, want %d; known %v", asked, n, known)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two presses at once, from two pages: one change, one row that records it.
func TestUseSavedTokenTwiceAtOnce(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	errs := make(chan error, 2)
	var both sync.WaitGroup
	both.Add(2)
	for range 2 {
		go func() {
			both.Done()
			both.Wait()
			_, _, err := r.m.UseSavedToken(r.s.ID, "")
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrRestarting) && !errors.Is(b, ErrNoSession) && !errors.Is(b, ErrNotLive) {
		t.Fatalf("%v and %v; want one that worked and one refused", a, b)
	}
	if len(r.l.asides) != 1 || len(r.audit.asides) != 1 {
		t.Fatalf("set aside %d times, audited %d", len(r.l.asides), len(r.audit.asides))
	}
}

// A press that was refused is not in the way of the next one.
func TestUseSavedTokenAgainAfterARefusal(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.l.saved = launcher.ErrStoreLocked
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, launcher.ErrStoreLocked) {
		t.Fatal(err)
	}
	r.l.saved = nil
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); err != nil {
		t.Fatal(err)
	}
}

// The start itself can still be refused, once the agent has ended: the row stays,
// and Restart goes on from it on the token.
func TestUseSavedTokenWhenTheStartIsRefused(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	boom := errors.New("boom")
	r.l.buildErr = boom
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if in := r.info(t, r.s.ID); !in.Exited || !in.Resumable {
		t.Fatalf("exited %v, resumable %v", in.Exited, in.Resumable)
	}
	r.l.buildErr = nil
	if ns, err := r.m.Restart(r.s.ID, ""); err != nil || ns.hostSignIn != hostSignInToken {
		t.Fatal(err)
	}
}

// Two sessions show the same refusal and the person logs in again in the other
// one: this one's button must not set the new sign-in aside.
func TestUseSavedTokenAfterANewLogin(t *testing.T) {
	for name, was := range map[string]launcher.SignIn{"refused": oldLogin, "ended": {Login: launcher.HostLoginEnded}} {
		t.Run(name, func(t *testing.T) {
			r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
			r.l.signIn(was)
			r.asksOnce(t, 1)
			r.l.signIn(newLogin)
			ns, signedIn, err := r.m.UseSavedToken(r.s.ID, "")
			if err != nil || signedIn != "new_login" || ns.hostSignIn != hostSignInOwn {
				t.Fatalf("%q, %v", signedIn, err)
			}
			if len(r.l.asides)+len(r.audit.asides) != 0 {
				t.Fatalf("set aside %+v, audited %+v", r.l.asides, r.audit.asides)
			}
		})
	}
}

// The refusal is over and another one comes: that one is about the sign-in there
// is then.
func TestRefusedSignInIsAskedPerRefusal(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.asksOnce(t, 1)
	r.write(t, `{"type":"user","message":{"role":"user","content":"x"}}`+"\n")
	_ = r.m.List()
	r.l.signIn(newLogin)
	r.write(t, refusedRecord(time.Now().Add(time.Second)))
	r.asksOnce(t, 2)
	if _, signedIn, err := r.m.UseSavedToken(r.s.ID, ""); err != nil || signedIn != "token" || len(r.l.asides) != 1 {
		t.Fatalf("%q, %v, set aside %+v", signedIn, err, r.l.asides)
	}
}

// The builds of one spawn share a check of the login, two spawns do not.
func TestSpawnHasACheckOfItsOwn(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	if _, _, err := r.m.UseSavedToken(r.s.ID, ""); err != nil {
		t.Fatal(err)
	}
	if c := r.l.checks; len(c) != 2 || c[0] == nil || c[1] == nil || c[0] == c[1] {
		t.Fatalf("checks %v", c)
	}
}

// CuliBox restarts while the card shows, and the person logs in again elsewhere: the
// button still knows which login was refused, and leaves the new one alone.
func TestRefusedSignInOutlivesCuliBox(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.card(t, r.s.ID, "saved")
	was := sidecarEntry(t, r.path, r.s.ID).RefusedSignIn
	for i := 0; was == nil && i < 500; i++ { // the card is there a moment before the record
		time.Sleep(10 * time.Millisecond)
		was = sidecarEntry(t, r.path, r.s.ID).RefusedSignIn
	}
	if was == nil || was.Login != launcher.HostLoginUsable || was.Mark != "old" {
		t.Fatalf("recorded %+v", was)
	}
	fb := newFakeBackend()
	fb.seedLive("claude-2")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{"claude-2": {Agent: "claude", Cwd: "/w", Created: time.Now(), HostSignIn: "own", RefusedSignIn: was}})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-2") })
	s, ok := m.Get("claude-2")
	if !ok || !s.signedInAgain(newLogin) || s.signedInAgain(oldLogin) {
		t.Fatalf("restored %v: the new login is not told from the refused one", ok)
	}
	if got := m.noteRefusedSignIn(s, true); got.at.IsZero() || got.asking || got.in.Mark != "old" {
		t.Fatalf("it is asked again, and would take the new login for the refused one: %+v", got)
	}
	// The refusal is over: the next one is about the login there is then.
	r.write(t, `{"type":"user","message":{"role":"user","content":"x"}}`+"\n")
	_ = r.m.List()
	if md := sidecarEntry(t, r.path, r.s.ID); md.RefusedSignIn != nil {
		t.Fatalf("still recorded: %+v", md.RefusedSignIn)
	}
}

// No answer is no login to remember: it is asked for again.
func TestRefusedSignInWithoutAnAnswerIsNotRecorded(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.l.signIn(launcher.SignIn{Login: launcher.HostLoginUnknown})
	r.card(t, r.s.ID, "unknown")
	r.m.saveRefusedSignIn(r.s) // as the question does once it is answered, a moment later
	if md := sidecarEntry(t, r.path, r.s.ID); md.RefusedSignIn != nil {
		t.Fatalf("recorded %+v", md.RefusedSignIn)
	}
}

// The options the session was started with can bring another address, so they go with
// the question.
func TestRefusedSignInIsAskedWithTheSessionsOptions(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.s.options = map[string]any{"extra": "on"}
	r.card(t, r.s.ID, "saved")
	if got := r.l.specs[0].Options; got["extra"] != "on" {
		t.Fatalf("asked with %+v", got)
	}
}

// A session on the token that was refused: with a key in the settings it was the key,
// with another address there it still was the token.
func TestLoginCardOfASessionOnTheToken(t *testing.T) {
	m := NewManager(&signInLauncher{ctlLauncher: &ctlLauncher{}}, nil, 1<<16, time.Minute)
	for kind, want := range map[string]string{
		"": savedTokenRefused, launcher.OtherRoute: savedTokenRefused, launcher.OtherUnknown: savedTokenRefused,
		launcher.OtherKey: savedTokenOther, launcher.OtherHelper: savedTokenOther,
		launcher.OtherToken: savedTokenOther, launcher.OtherProvider: savedTokenOther,
	} {
		was := refusedSignIn{in: launcher.SignIn{Login: launcher.HostLoginUsable, Other: launcher.OtherSignIn{Kind: kind}}, at: time.Now()}
		if got := m.loginCardOf(hostSignInToken, was); got.saved != want || (got.other != nil) != (want == savedTokenOther) {
			t.Errorf("%q: %+v, want %q", kind, got, want)
		}
	}
}

// An answer about the saved token is shown for a while when no newer one comes, then
// no more.
func TestSavedTokenAnswerGetsTooOld(t *testing.T) {
	cardTimes(t, time.Millisecond, time.Minute, time.Minute)
	keep := savedTokenKeep
	savedTokenKeep = 300 * time.Millisecond
	t.Cleanup(func() { savedTokenKeep = keep })
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.card(t, r.s.ID, "saved")
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	r.l.mu.Lock()
	r.l.hang = hang
	r.l.mu.Unlock()
	r.card(t, r.s.ID, "checking")
}

// The token is there but cannot be read when the session starts: it runs on the
// refused sign-in, and says so.
func TestUseSavedTokenThatCannotBeRead(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	r.l.unread = errors.New("no key")
	if _, signedIn, err := r.m.UseSavedToken(r.s.ID, ""); err != nil || signedIn != "own_login" {
		t.Fatalf("%q, %v", signedIn, err)
	}
}

// Sessions outlive CuliBox: after its restart the card still knows whose sign-in
// it is.
func TestHostSignInRestored(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-2")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{"claude-2": {Agent: "claude", Cwd: "/w", Created: time.Now(), HostSignIn: "own"}})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-2") })
	if s, ok := m.Get("claude-2"); !ok || s.hostSignIn != hostSignInOwn {
		t.Fatalf("restored: %v", ok)
	}
}
