package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	for name, tc := range map[string]struct {
		tail string
		want bool
	}{
		"the last thing":              {user + after, true},
		"then only bookkeeping":       {user + after + book, true},
		"then another system record":  {after + `{"type":"system","subtype":"turn_duration"}` + "\n", true},
		"no timestamp":                {refusedRecord(time.Time{}), true},
		"from the run before":         {user + before, false},
		"the person wrote again":      {after + user, false},
		"a slash command since":       {after + command, false},
		"an older one, as a message":  {after + `{"type":"user","message":{"role":"user","content":"<command-name>/login</command-name>"}}` + "\n", false},
		"answered since":              {after + `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}` + "\n", false},
		"another API error":           {strings.NewReplacer("authentication_failed", "rate_limit", "401", "429").Replace(after), false},
		"a 403":                       {strings.Replace(after, `"apiErrorStatus":401`, `"apiErrorStatus":403`, 1), false},
		"the words alone, by a model": {`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Please run /login · API Error: 401"}]}}` + "\n", false},
		"the fields, by a user":       {strings.Replace(after, `"role":"assistant"`, `"role":"user"`, 1), false},
	} {
		if p, _ := parsePeekTailCut([]byte(tc.tail), false, created); p.LoginRefused != tc.want {
			t.Errorf("%s: LoginRefused %v, want %v", name, p.LoginRefused, tc.want)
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
		applyLoginNeed(&in, savedTokenReady)
		if in.Need != c.want || (in.SavedToken != "") != (c.want == "login") {
			t.Errorf("%q exited %v: %q %q", c.need, c.exited, in.Need, in.SavedToken)
		}
	}
}

// signInLauncher is a launcher of a default account, as far as this file asks it.
type signInLauncher struct {
	*ctlLauncher
	names    launcher.SpawnEnvNames // of the next start
	saved    error
	asideErr error
	asides   int
}

func (l *signInLauncher) AccountFor(launcher.SpawnSpec) (account.Resolved, error) {
	return account.DefaultResolved("/d/.claude"), nil
}

func (l *signInLauncher) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, err := l.ctlLauncher.Build(spec)
	return argv, env, l.names, err
}

func (l *signInLauncher) SavedToken() error { return l.saved }

func (l *signInLauncher) SetLoginAside() error {
	if l.asideErr != nil {
		return l.asideErr
	}
	l.asides++
	l.names = launcher.SpawnEnvNames{AccountToken: true} // what the real one answers from here on
	return nil
}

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
	l := &signInLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/claude"}, names: names}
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

func TestListLoginNeed(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	for _, c := range []struct {
		saved error
		want  string
	}{{nil, "saved"}, {launcher.ErrStoreLocked, "locked"}, {launcher.ErrAccountNoToken, "none"}, {errors.New("x"), "none"}} {
		r.l.saved = c.saved
		if in := r.info(t, r.s.ID); in.Need != "login" || in.SavedToken != c.want || in.Attention != "block" {
			t.Errorf("%v: need %q, saved token %q, attention %q; want %q", c.saved, in.Need, in.SavedToken, in.Attention, c.want)
		}
	}
	// It goes away by itself.
	r.write(t, refusedRecord(time.Now().Add(time.Second))+`{"type":"user","message":{"role":"user","content":"hello again"}}`+"\n")
	if in := r.info(t, r.s.ID); in.Need == "login" || in.SavedToken != "" {
		t.Errorf("after a message: need %q, saved token %q", in.Need, in.SavedToken)
	}
	if md := sidecarEntry(t, r.path, r.s.ID); md.HostSignIn != "own" {
		t.Errorf("recorded as %q", md.HostSignIn)
	}
}

func TestListLoginNeedOnTheSavedToken(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{AccountToken: true})
	if in := r.info(t, r.s.ID); in.Need != "login" || in.SavedToken != "refused" {
		t.Fatalf("need %q, saved token %q", in.Need, in.SavedToken)
	}
	if _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrLoginNotRefused) {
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
	if _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrLoginNotRefused) {
		t.Fatal(err)
	}
}

func TestUseSavedToken(t *testing.T) {
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	shell, err := r.m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: r.s.Cwd, ParentID: r.s.ID})
	if err != nil {
		t.Fatal(err)
	}
	ns, err := r.m.UseSavedToken(r.s.ID, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.l.last(); got.Resume != "abcd-1234" || got.Name != "api" || got.Cwd != r.s.Cwd || got.Actor != "bearer" {
		t.Fatalf("restarted as %+v", got)
	}
	if _, ok := r.m.Get(r.s.ID); ok || r.l.asides != 1 {
		t.Fatalf("the old row is listed: %v; set aside %d times", ok, r.l.asides)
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

// Whatever says no, says it before anything changes: the agent runs on.
func TestUseSavedTokenRefusals(t *testing.T) {
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		set    func(r *signInRig, t *testing.T)
		want   error
		audits int
	}{
		"store locked":  {func(r *signInRig, _ *testing.T) { r.l.saved = launcher.ErrStoreLocked }, launcher.ErrStoreLocked, 0},
		"no token":      {func(r *signInRig, _ *testing.T) { r.l.saved = launcher.ErrAccountNoToken }, launcher.ErrAccountNoToken, 0},
		"no audit":      {func(r *signInRig, _ *testing.T) { r.audit.asideErr = boom }, ErrLoginAsideAudit, 0},
		"no auditor":    {func(r *signInRig, _ *testing.T) { r.m.SetSpawnAudit(nil) }, ErrLoginAsideAudit, 0},
		"login unknown": {func(r *signInRig, _ *testing.T) { r.l.asideErr = launcher.ErrLoginUnknown }, launcher.ErrLoginUnknown, 1},
		"signed in anew": {func(r *signInRig, t *testing.T) {
			r.write(t, `{"type":"user","message":{"role":"user","content":"x"}}`+"\n")
		}, ErrLoginNotRefused, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
			c.set(r, t)
			if _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, c.want) {
				t.Fatalf("err %v, want %v", err, c.want)
			}
			if in := r.info(t, r.s.ID); in.Exited || r.l.asides != 0 || len(r.audit.asides) != c.audits {
				t.Fatalf("exited %v, set aside %d times, audited %d", in.Exited, r.l.asides, len(r.audit.asides))
			}
		})
	}
	r := newSignInRig(t, launcher.SpawnEnvNames{OwnLogin: true})
	if _, err := r.m.UseSavedToken("nobody", ""); !errors.Is(err, ErrNoSession) {
		t.Fatal(err)
	}
	_ = r.s.signal(9)
	waitStatus(t, r.s, statusExited, 5*time.Second)
	if _, err := r.m.UseSavedToken(r.s.ID, ""); !errors.Is(err, ErrNotLive) {
		t.Fatalf("ended: %v", err)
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
