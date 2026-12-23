package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// onTokenLauncher runs under the default account and says, as the real launcher
// does, whether the account's token went into the env.
type onTokenLauncher struct {
	tieredLauncher
	onToken *bool
}

func (l onTokenLauncher) AccountFor(launcher.SpawnSpec) (account.Resolved, error) {
	return account.DefaultResolved("/d/.claude"), nil
}

func (l onTokenLauncher) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, err := l.tieredLauncher.Build(spec)
	return argv, env, launcher.SpawnEnvNames{AccountToken: *l.onToken}, err
}

var _ launcher.NamedBuilder = onTokenLauncher{}

// account_token says a box runs on its account's token. It is kept in the
// session record, so a daemon restart still knows it.
func TestAccountTokenRecordedAndRestored(t *testing.T) {
	onToken := true
	l := onTokenLauncher{tieredLauncher: tieredLauncher{argv: sleepArgv, runtime: config.RuntimeBox}, onToken: &onToken}
	path := filepath.Join(t.TempDir(), "sessions.json")
	fb := newFakeBackend()
	m := NewManager(l, fb, 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	m.SetBoxes(&fakeBoxes{})
	m.SetSpawnAudit(&fakeSpawnAudit{})
	with, err := m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(with.ID) })
	onToken = false
	without, err := m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(without.ID) })

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("sidecar %s: %v", raw, err)
	}
	if v := file[with.ID]["account_token"]; v != true {
		t.Fatalf("sidecar of the session on the token: account_token = %v, want true", v)
	}
	if v, ok := file[without.ID]["account_token"]; ok {
		t.Fatalf("sidecar of the other session carries account_token = %v", v)
	}

	fb.seedLive(with.ID)
	fb.seedLive(without.ID)
	m2 := NewManager(l, fb, 1<<16, time.Minute)
	if err := m2.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	m2.SetBoxes(&fakeBoxes{})
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{with.ID: true, without.ID: false} {
		s, ok := m2.Get(id)
		if !ok {
			t.Fatalf("session %s not restored", id)
		}
		if s.accountToken != want {
			t.Fatalf("restored %s: accountToken = %v, want %v", id, s.accountToken, want)
		}
	}
}

// A record from a build before account_token has no such key: it reads as not
// on the token.
func TestAccountTokenMissingFromOldRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	old := `{"claude-1":{"agent":"claude","created":"2026-01-01T00:00:00Z","runtime":"box","box":"box-1"}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	if md, ok := sc.all()["claude-1"]; !ok || md.AccountToken {
		t.Fatalf("old record = %+v (present %v), want account_token false", md, ok)
	}
}

// One box has one quota file, so it counts as the token's only when no agent
// session in it may run on another credential. A shell says nothing either way.
// A claude-box record is from before Combine, when that account only ever ran
// on its own token.
func TestBoxFilesAccountToken(t *testing.T) {
	agent := func(box, acct string, onToken bool) *Session {
		return &Session{Box: box, Account: acct, agentKind: true, accountToken: onToken}
	}
	for _, c := range []struct {
		name     string
		sessions []*Session
		want     bool
	}{
		{"on the token", []*Session{agent("box-1", "", true)}, true},
		{"not on the token", []*Session{agent("box-1", "", false)}, false},
		{"one of two is not", []*Session{agent("box-1", "", true), agent("box-1", "", false)}, false},
		{"shell beside an agent on the token", []*Session{agent("box-1", "", true), {Box: "box-1"}}, true},
		{"shell alone", []*Session{{Box: "box-1"}}, false},
		{"claude-box record without the key", []*Session{agent("box-1", account.BoxAccount, false)}, true},
	} {
		m, state := newBoxFilesManager(t)
		for i, s := range c.sessions {
			m.sessions[string(rune('a'+i))] = s
		}
		dir := filepath.Join(boxHome(state, "box-1"), ".claude")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		got := m.BoxFiles(".claude/x.json", 4096)
		if len(got) != 1 || got[0].AccountToken != c.want {
			t.Errorf("%s: BoxFiles = %+v, want AccountToken %v", c.name, got, c.want)
		}
	}
}
