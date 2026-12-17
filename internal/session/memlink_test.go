package session

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

type linkCall struct{ account, cwd string }

// linkLauncher is a cloneLauncher that also links project memory and names a
// login folder.
type linkLauncher struct {
	cloneLauncher
	mu    sync.Mutex
	calls []linkCall
	err   error
	login string
}

func (l *linkLauncher) LinkProjectMemory(account, cwd string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, linkCall{account, cwd})
	return l.err
}

func (l *linkLauncher) LoginDir(string) (string, error) { return l.login, nil }

func (l *linkLauncher) got() []linkCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]linkCall{}, l.calls...)
}

func TestHostSpawnLinksProjectMemory(t *testing.T) {
	cwd := t.TempDir()
	login := t.TempDir()
	for _, c := range []struct {
		name    string
		acct    bool // linked account
		inherit bool
		runtime string
		login   bool
		err     error
		want    int
	}{
		{"linked inheriting", true, true, config.RuntimeHost, false, nil, 1},
		{"link error is not fatal", true, true, config.RuntimeHost, false, errors.New("boom"), 1},
		{"default account", false, true, config.RuntimeHost, false, nil, 0},
		{"inherit off", true, false, config.RuntimeHost, false, nil, 0},
		{"box runtime", true, true, config.RuntimeBox, false, nil, 0},
		{"login session", true, true, config.RuntimeHost, true, nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, _ := testCloneLauncher(t, c.runtime)
			base.clone = nil
			if c.acct {
				w := workAccount(c.inherit)
				base.acct = &w
			}
			l := &linkLauncher{cloneLauncher: base, err: c.err, login: login}
			m := NewManager(l, nil, 1<<16, time.Minute)
			m.SetBoxes(&fakeBoxes{})
			m.SetSpawnAudit(&fakeSpawnAudit{})
			spec := launcher.SpawnSpec{Agent: "x", Cwd: cwd, Account: "work", Runtime: c.runtime, Login: c.login}
			if c.login {
				spec.Cwd = ""
			}
			s, err := m.Spawn(spec)
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			t.Cleanup(func() { _ = m.Kill(s.ID) })
			calls := l.got()
			if len(calls) != c.want {
				t.Fatalf("LinkProjectMemory calls = %v, want %d", calls, c.want)
			}
			if c.want == 1 && calls[0] != (linkCall{"work", cwd}) {
				t.Fatalf("call = %+v, want work/%s", calls[0], cwd)
			}
		})
	}
}
