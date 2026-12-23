package launcher

import (
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/secretchain"
)

// Asked for a whole list of conversations while the store is locked, so it reads
// no value (checkResolver fails the test) and answers as Build would.
func TestWaitsForStore(t *testing.T) {
	const locked, there = secretchain.StoredLocked, secretchain.Present
	work := workAcct("/d")
	work.TokenSecret = "WORK_TOK"
	box := account.TokenID(account.Default)
	for name, c := range map[string]struct {
		cfg     config.AgentConfig
		acct    string
		runtime string
		pres    map[string]secretchain.Presence
		want    bool
	}{
		"nothing stored":         {config.AgentConfig{}, "", config.RuntimeHost, nil, false},
		"secret locked":          {config.AgentConfig{Secrets: []string{"A", "B"}}, "", config.RuntimeHost, map[string]secretchain.Presence{"A": there, "B": locked}, true},
		"secret readable":        {config.AgentConfig{Secrets: []string{"A"}}, "", config.RuntimeHost, map[string]secretchain.Presence{"A": there}, false},
		"account token":          {config.AgentConfig{}, "work", config.RuntimeHost, map[string]secretchain.Presence{"WORK_TOK": locked}, true},
		"box token in a box":     {config.AgentConfig{}, "default", config.RuntimeBox, map[string]secretchain.Presence{box: locked}, true},
		"box token on Host":      {config.AgentConfig{}, "default", config.RuntimeHost, map[string]secretchain.Presence{box: locked}, false},
		"box signs in by itself": {config.AgentConfig{Env: map[string]string{account.TokenEnv: "x"}}, "default", config.RuntimeBox, map[string]secretchain.Presence{box: locked}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c.cfg.Name, c.cfg.Bin = "p", "/usr/bin/claude"
			l := New([]config.AgentConfig{c.cfg}, checkResolver{t: t, pres: c.pres}, nil)
			l.SetAccounts(personalAccounts{fakeAccounts{"work": work}})
			l.SetAccountTokenStore(checkResolver{t: t})
			if got := l.WaitsForStore(SpawnSpec{Agent: "p", Account: c.acct, Runtime: c.runtime}); got != c.want {
				t.Fatalf("waits = %v", got)
			}
		})
	}
	if l := New(nil, checkResolver{t: t}, nil); l.WaitsForStore(SpawnSpec{Agent: "gone"}) {
		t.Error("a project that is gone waits for the store")
	}
}
