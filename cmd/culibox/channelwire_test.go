package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	chat "github.com/culiops/culibox/internal/channel"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/savedprompts"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/web"
)

// fakeRemote is a session manager with one waiting session.
type fakeRemote struct {
	waits []session.RemoteWait
	err   error
	got   session.RemoteAnswer
}

func (f *fakeRemote) RemoteWaits() []session.RemoteWait { return f.waits }
func (f *fakeRemote) RemoteRead(id, prompt string) (session.RemoteContent, error) {
	return session.RemoteContent{Text: id + " " + prompt, Command: "ls", Questions: []session.RemoteQuestion{
		{Text: "Which?", Multi: true, Options: []session.RemoteOption{{Label: "A", Description: "first"}, {Label: "B"}}}}}, f.err
}
func (f *fakeRemote) RemoteAnswer(_ context.Context, id, prompt string, a session.RemoteAnswer) (string, error) {
	f.got = a
	return id + " " + prompt, f.err
}
func (f *fakeRemote) RemoteArrived(id, prompt, receipt string) bool {
	return receipt == id+" "+prompt
}

// The two sides name kinds and verdicts by the same words; neither may drift.
func TestChannelSessionWords(t *testing.T) {
	for a, b := range map[string]string{
		string(session.RemoteKindWorking): string(chat.KindWorking), string(session.RemoteKindFinished): string(chat.KindFinished),
		string(session.RemoteKindQuestion): string(chat.KindQuestion), string(session.RemoteKindPermission): string(chat.KindPermission),
		session.RemoteDeny: chat.VerdictDeny, session.RemoteAllow: chat.VerdictAllow,
	} {
		if a != b {
			t.Errorf("a session says %q, a channel %q", a, b)
		}
	}
}

func TestChannelSessions(t *testing.T) {
	since := time.Unix(100, 0)
	f := &fakeRemote{waits: []session.RemoteWait{
		{ID: "web-3", Project: "web", Name: "fix the login", Box: "box-1", Kind: "question", Prompt: "c:1", Since: since, Text: true, Choose: true},
		{ID: "ops-1", Project: "ops", Host: true, Kind: "permission", Prompt: "c:2", Need: "sso", Deny: true, Allow: true},
		{ID: "ops-2", Project: "ops", Name: "x", Kind: "working"},
		{ID: "ops-3", Project: "ops", Name: "y", Kind: "finished", Prompt: "c:3", Need: "login"},
		{ID: "ops-4", Project: "ops", Name: "z", Kind: "finished", Prompt: "c:4", Need: "store_locked"},
	}}
	s := channelSessions{f}
	want := []chat.Entry{
		{Ref: "web-3", Prompt: "c:1", Kind: chat.KindQuestion, Project: "web", Title: "fix the login", Group: "box-1", Since: since,
			Path: "/#session=web-3", Can: chat.Can{Text: true, Choose: true}},
		{Ref: "ops-1", Prompt: "c:2", Kind: chat.KindPermission, Project: "ops", Title: "ops-1", Host: true,
			Note: "Its AWS sign-in has expired: sign in again in CuliBox.", Path: "/#session=ops-1", Can: chat.Can{Deny: true, Allow: true}},
		{Ref: "ops-2", Kind: chat.KindWorking, Project: "ops", Title: "x", Path: "/#session=ops-2"},
		{Ref: "ops-3", Prompt: "c:3", Kind: chat.KindFinished, Project: "ops", Title: "y", Note: "Its agent is not signed in: open CuliBox.", Path: "/#session=ops-3"},
		{Ref: "ops-4", Prompt: "c:4", Kind: chat.KindFinished, Project: "ops", Title: "z", Note: "The encrypted store is locked: unlock it in CuliBox.", Path: "/#session=ops-4"},
	}
	if got := s.Entries(); s.Name() != "sessions" || !reflect.DeepEqual(got, want) {
		t.Errorf("entries of %q:\n got %+v\nwant %+v", s.Name(), got, want)
	}

	c, err := s.Read("web-3", "c:1")
	if wantC := (chat.Content{Text: "web-3 c:1", Command: "ls", Questions: []chat.Question{
		{Text: "Which?", Multi: true, Options: []chat.Option{{Label: "A", Description: "first"}, {Label: "B"}}}}}); err != nil || !reflect.DeepEqual(c, wantC) {
		t.Errorf("read: %+v, %v", c, err)
	}
	in := chat.Answer{Text: "go on", Picks: []chat.Pick{{Options: []int{0, 1}}, {Own: "mine"}}, Verdict: chat.VerdictAllow, Command: "ls"}
	receipt, err := s.Answer(context.Background(), "web-3", "c:1", in)
	if wantA := (session.RemoteAnswer{Text: "go on", Picks: []session.RemotePick{{Options: []int{0, 1}}, {Own: "mine"}}, Verdict: "allow", Command: "ls"}); err != nil || !reflect.DeepEqual(f.got, wantA) {
		t.Errorf("answer: %+v, %v", f.got, err)
	}
	if !s.Arrived("web-3", "c:1", receipt) || s.Arrived("web-3", "c:1", "other") {
		t.Error("the receipt is not the session's")
	}

	// A refusal is told as one, with whether the session was touched.
	f.err = fmt.Errorf("answer: %w", session.ErrRemoteGone)
	if _, err = s.Read("web-3", "c:1"); !errors.Is(err, chat.ErrGone) {
		t.Errorf("gone: %v", err)
	}
	f.err = &session.RemoteRefusal{Reason: "Not now.", Touched: true}
	var no *chat.Refusal
	if _, err = s.Answer(context.Background(), "web-3", "c:1", in); !errors.As(err, &no) || *no != (chat.Refusal{Reason: "Not now.", Touched: true}) {
		t.Errorf("refused: %v", err)
	}
	f.err = errors.New("the terminal is gone")
	if _, err = s.Answer(context.Background(), "web-3", "c:1", in); err != f.err {
		t.Errorf("another error: %v", err)
	}
}

func TestChannelProjects(t *testing.T) {
	all := []config.AgentConfig{{Name: "web", Bin: "claude", BoxOnly: true}, {Name: "sh", Bin: "/usr/bin/zsh"}, {Name: "other", Bin: "some-agent"}, {Name: "a", Bin: "/usr/local/bin/claude"}}
	got := channelProjects(all, func(p string) []chat.App {
		if p == "web" {
			return []chat.App{{Name: "1cost", Title: "1cost"}}
		}
		return nil
	})
	want := []chat.Project{
		{Name: "a", MayHost: true, Known: true, Apps: []chat.App{}},
		{Name: "other", MayHost: true, Known: false, Apps: []chat.App{}},
		{Name: "web", MayHost: false, Known: true, Apps: []chat.App{{Name: "1cost", Title: "1cost"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestChannelStoreState(t *testing.T) {
	until := time.Unix(500, 0)
	var s secretstore.Status
	looks := 0
	get := channelStoreState(func() secretstore.Status { looks++; return s })
	for _, c := range []struct {
		in   secretstore.Status
		want chat.StoreState
	}{
		{secretstore.Status{PassphraseMode: true}, chat.StoreState{Locks: true}},
		{secretstore.Status{Initialized: true, PassphraseMode: true, ExpiresAt: until}, chat.StoreState{Ready: true, Until: until, Locks: true}},
		{secretstore.Status{Initialized: true, PassphraseMode: true, Locked: true}, chat.StoreState{Ready: true, Locked: true, Locks: true}},
		// macOS: the key cannot be read, then it can, and a later look that fails is no lock by hand.
		{secretstore.Status{Initialized: true, Unavailable: &secretstore.UnavailableError{}}, chat.StoreState{Ready: true, Locked: true}},
		{secretstore.Status{Initialized: true}, chat.StoreState{Ready: true}},
		{secretstore.Status{Initialized: true, Unavailable: &secretstore.UnavailableError{}}, chat.StoreState{Ready: true}},
	} {
		if s = c.in; get() != c.want {
			t.Errorf("%+v: %+v, want %+v", c.in, get(), c.want)
		}
	}
	if looks != 5 {
		t.Errorf("%d looks: an open store without a lock by hand is looked at again", looks)
	}
}

// fakeChat is a chat product that only connects.
type fakeChat struct{}

func (fakeChat) Caps() chat.Caps             { return chat.Caps{Text: true, MaxText: 1000} }
func (fakeChat) About() chat.About           { return chat.About{Name: "@a_bot"} }
func (fakeChat) PairLink(code string) string { return "https://chat.example/" + code }
func (fakeChat) Send(context.Context, string, chat.Message) (chat.Sent, error) {
	return chat.Sent{ID: "1"}, nil
}
func (fakeChat) Edit(context.Context, string, string, chat.Message) (chat.Sent, error) {
	return chat.Sent{ID: "1"}, nil
}
func (fakeChat) SetButtons(context.Context, string, string, [][]chat.Button) error { return nil }
func (fakeChat) Drop(context.Context) error                                        { return nil }
func (fakeChat) Run(ctx context.Context, _ chat.Inbox) error                       { <-ctx.Done(); return ctx.Err() }

type channelLog struct {
	mu   sync.Mutex
	rows []broker.CredEvent
	said []string
}

func (l *channelLog) RecordCred(e broker.CredEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, e)
	return nil
}
func (l *channelLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.said = append(l.said, fmt.Sprintf(format, args...))
}

// A bot is connected through the wiring: its token is in the encrypted store and
// nowhere else, the audit log has the row, and the store counts as in use.
func TestChannelWire(t *testing.T) {
	dir, l := t.TempDir(), &channelLog{}
	vault := secretstore.Open(dir, secretstore.NewFakeKeeper(true), nil)
	if err := vault.Init([]byte("a long passphrase"), "test"); err != nil {
		t.Fatal(err)
	}
	if err := vault.Unlock([]byte("a long passphrase"), time.Hour, "test"); err != nil {
		t.Fatal(err)
	}
	token := "12345:" + strings.Repeat("A", 35)
	c := newChannels(channelDeps{dataDir: dir, sessions: &fakeRemote{}, secrets: vault, store: vault.Status, audit: l, logf: l.logf,
		projects: func() []config.AgentConfig { return []config.AgentConfig{{Name: "web", Bin: "claude"}} },
		drivers:  []chat.Driver{{Name: "fake", Title: "Fake", Open: func(context.Context, string, chat.Cursor) (chat.Channel, error) { return fakeChat{}, nil }}}})
	if c == nil {
		t.Fatal(l.said)
	}
	var srv web.Server
	if c.serveOn(&srv); srv.Channels == nil {
		t.Fatal("the web server has no channels")
	}
	c.start()
	defer c.stop()
	if c.connected() {
		t.Error("connected before a bot is")
	}
	if err := srv.Channels.Connect(context.Background(), "fake", token, "web"); err != nil {
		t.Fatal(err)
	}
	if !c.connected() {
		t.Error("not connected")
	}
	if b, err := vault.Get(chat.SecretID("fake")); err != nil || string(b) != token {
		t.Errorf("the store holds %q, %v", b, err)
	}
	if v := srv.Channels.View(); len(v.Projects) != 1 || v.Projects[0].Name != "web" || !v.StoreReady || v.StoreLocked || !v.StoreLocks {
		t.Errorf("view: %+v", v)
	}
	c.stop()
	if !slices.ContainsFunc(l.rows, func(e broker.CredEvent) bool {
		return e.Action == chat.AuditConnected && e.Kind == "channel" && e.Name == "fake" && e.Actor == "web"
	}) {
		t.Errorf("rows: %+v", l.rows)
	}
	if strings.Contains(fmt.Sprint(l.rows, l.said), token) {
		t.Error("the token is in a row or a log line")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "channels.db*"))
	if len(files) == 0 {
		t.Fatal("no database in the data folder")
	}
	for _, f := range files {
		if b, err := os.ReadFile(f); err != nil || strings.Contains(string(b), token) {
			t.Errorf("%s holds the token, or: %v", f, err)
		}
	}
}

// A project that is deleted loses what its sessions may send: a new one of the
// same name starts at Off, and its saved items are still taken too.
func TestChannelForgetsADeletedProject(t *testing.T) {
	dir, l := t.TempDir(), &channelLog{}
	vault := secretstore.Open(dir, secretstore.NewFakeKeeper(true), nil)
	if err := errors.Join(vault.Init([]byte("a long passphrase"), "test"), vault.Unlock([]byte("a long passphrase"), time.Hour, "test")); err != nil {
		t.Fatal(err)
	}
	ps, err := store.Open(filepath.Join(dir, "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm := web.NewProfileManager(nil, nil, config.RuntimeHost, nil, ps, func([]config.AgentConfig) {})
	pm.SetAudit(l)
	c := newChannels(channelDeps{dataDir: dir, sessions: &fakeRemote{}, secrets: vault, store: vault.Status, audit: l, logf: l.logf, projects: pm.All,
		drivers: []chat.Driver{{Name: "fake", Title: "Fake", Open: func(context.Context, string, chat.Cursor) (chat.Channel, error) { return fakeChat{}, nil }}}})
	if c == nil {
		t.Fatal(l.said)
	}
	defer c.stop()
	saved := savedprompts.New(filepath.Join(dir, savedprompts.FileName))
	srv := &web.Server{Profiles: pm, CredAudit: l}
	srv.UseSaved(saved)
	c.serveOn(srv)
	for _, n := range []string{"web", "ops"} {
		if _, err := pm.Create(config.AgentConfig{Name: n, Bin: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := saved.Add(savedprompts.Item{Kind: savedprompts.Prompt, Name: "a", Project: "web", Text: "x"}, func(savedprompts.Item) error { return nil }); err != nil {
		t.Fatal(err)
	}
	c.start()
	err = errors.Join(c.Connect(context.Background(), "fake", "12345:"+strings.Repeat("A", 35), "web"),
		c.SetLevels("fake", map[string]chat.Level{"web": chat.LevelAnswer, "ops": chat.LevelRead}, "web"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pm.Delete("web"); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.Create(config.AgentConfig{Name: "web", Bin: "claude"}); err != nil {
		t.Fatal(err)
	}
	if got := c.View().Channels[0].Levels; got["web"].AtLeast(chat.LevelName) || got["ops"] != chat.LevelRead {
		t.Errorf("levels after web was deleted and made again: %v", got)
	}
	if items, err := saved.List(); err != nil || len(items) != 0 {
		t.Errorf("its saved items: %v, %v", items, err)
	}
}

// Channels that cannot be opened are none at all: no route, nothing to stop.
func TestChannelWireWithoutADatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := &channelLog{}
	c := newChannels(channelDeps{dataDir: file, sessions: &fakeRemote{}, logf: l.logf, audit: l,
		store: func() secretstore.Status { return secretstore.Status{} }, projects: func() []config.AgentConfig { return nil }})
	var srv web.Server
	c.serveOn(&srv)
	c.start()
	if c.stop(); c != nil || srv.Channels != nil || c.connected() || len(l.said) != 1 {
		t.Errorf("channels %v, the server's %v, log %q", c, srv.Channels, l.said)
	}
}

// The channels start when all they read is wired and before the first request,
// and stop while the sessions are still attached.
func TestChannelOrder(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	at := -1
	for _, s := range []string{"appsEng := startApps(", "channels := newChannels(", "channels.serveOn(srv)", "mgr.SetStoreLocked(", "channels.start()", "srv.Handler()}", "channels.stop,"} {
		i := strings.Index(string(b), s)
		if i <= at {
			t.Errorf("%s is not after what comes before it", s)
		}
		at = i
	}
	var steps []string
	sig := make(chan os.Signal, 1)
	sig <- syscall.SIGTERM
	awaitShutdown(sig, shutdownSteps{
		StopApps:      func() { steps = append(steps, "apps") },
		StopChannels:  func() { steps = append(steps, "channels") },
		DrainEgress:   func(context.Context) { steps = append(steps, "drain") },
		DetachAll:     func() int { steps = append(steps, "detach"); return 0 },
		StopAnalytics: func() {},
		ShutdownHTTP:  func(context.Context) error { return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, " "); got != "apps channels drain detach" {
		t.Errorf("the steps of a stop: %s", got)
	}
}
