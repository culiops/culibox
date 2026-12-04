package secretchain

import (
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/secretstore"
)

// acctProbe is a store that answers Check by id (List/Status) and fails the
// test if anything decrypts a value.
type acctProbe struct {
	t      *testing.T
	ids    []string
	locked bool
}

func (p acctProbe) Get(string) ([]byte, error) {
	p.t.Fatal("AccountTokenPresence decrypted a value")
	return nil, nil
}

func (p acctProbe) List() ([]secretstore.Entry, error) {
	out := make([]secretstore.Entry, len(p.ids))
	for i, id := range p.ids {
		out[i] = secretstore.Entry{ID: id}
	}
	return out, nil
}

func (p acctProbe) Status() secretstore.Status {
	return secretstore.Status{Initialized: true, Locked: p.locked}
}

func TestAccountTokenPresence(t *testing.T) {
	own := account.Account{Name: "work", Provider: "claude", TokenSecret: "ACCT_WORK_TOKEN"}
	foreign := account.Account{Name: "work", Provider: "claude", TokenSecret: "GH_KEY"}
	envOnly, _ := New([]config.SecretSource{envSrc}, nil)
	mk := func(ids []string, locked bool) *Chain {
		c, err := New([]config.SecretSource{storeSrc}, acctProbe{t: t, ids: ids, locked: locked})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	cases := []struct {
		name  string
		a     account.Account
		store *Chain
		want  Presence
	}{
		{"own id stored", own, mk([]string{"ACCT_WORK_TOKEN"}, false), Present},
		{"own id stored, locked", own, mk([]string{"ACCT_WORK_TOKEN"}, true), StoredLocked},
		{"own id not stored", own, mk(nil, false), Absent},
		{"foreign id never read from the store", foreign, mk([]string{"GH_KEY"}, false), Absent},
		{"no store wired", own, nil, Absent},
		{"no token", account.Account{Name: "work"}, mk([]string{"ACCT_WORK_TOKEN"}, false), Absent},
	}
	for _, c := range cases {
		got, err := AccountTokenPresence(envOnly, c.store, c.a)
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	// The secret_sources chain answers first: an env value wins.
	t.Setenv("ACCT_WORK_TOKEN", "from-env")
	if got, err := AccountTokenPresence(envOnly, mk(nil, true), own); err != nil || got != Present {
		t.Fatalf("env first: %v, %v", got, err)
	}
}

// timedProbe is acctProbe whose entries carry a modification time.
type timedProbe struct {
	acctProbe
	at map[string]time.Time
}

func (p timedProbe) List() ([]secretstore.Entry, error) {
	var out []secretstore.Entry
	for id, t := range p.at {
		out = append(out, secretstore.Entry{ID: id, Updated: t})
	}
	return out, nil
}

// AccountTokenSaved: when the token was saved is the store entry's time, and only
// when the source that wins for the token is the store (never an env or file
// source's value), without decrypting anything.
func TestAccountTokenSaved(t *testing.T) {
	saved := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	own := account.Account{Name: "work", Provider: "claude", TokenSecret: "ACCT_WORK_TOKEN"}
	foreign := account.Account{Name: "work", Provider: "claude", TokenSecret: "GH_KEY"}
	probe := timedProbe{acctProbe{t: t}, map[string]time.Time{"ACCT_WORK_TOKEN": saved, "GH_KEY": saved, "BOTH": saved}}
	storeChain, err := New([]config.SecretSource{storeSrc}, probe)
	if err != nil {
		t.Fatal(err)
	}
	none, _ := New([]config.SecretSource{envSrc}, nil)
	// A store source of secret_sources holds the token.
	if got, ok := AccountTokenSaved(storeChain, nil, foreign); !ok || !got.Equal(saved) {
		t.Errorf("token in a store source: %v, %v", got, ok)
	}
	// The account's own pasted token lives in the store-only chain.
	if got, ok := AccountTokenSaved(none, storeChain, own); !ok || !got.Equal(saved) {
		t.Errorf("own pasted token: %v, %v", got, ok)
	}
	// A foreign id is never read from the store-only chain.
	if _, ok := AccountTokenSaved(none, storeChain, foreign); ok {
		t.Error("a foreign token_secret was looked up in the account store")
	}
	// An env source that has the name wins over a store entry behind it: not the store's token.
	t.Setenv("BOTH", "from-env")
	envFirst, _ := New([]config.SecretSource{envSrc, storeSrc}, probe)
	if _, ok := AccountTokenSaved(envFirst, storeChain, account.Account{Name: "w", Provider: "claude", TokenSecret: "BOTH"}); ok {
		t.Error("a token that comes from an env source has a saved time")
	}
	// Nothing: no token, not stored, an entry with no time.
	if _, ok := AccountTokenSaved(storeChain, nil, account.Account{Name: "w"}); ok {
		t.Error("no token_secret has a saved time")
	}
	if _, ok := AccountTokenSaved(none, storeChain, account.Account{Name: "w", Provider: "claude", TokenSecret: "ACCT_W_TOKEN"}); ok {
		t.Error("a token the store does not hold has a saved time")
	}
	zero, _ := New([]config.SecretSource{storeSrc}, timedProbe{acctProbe{t: t}, map[string]time.Time{"GH_KEY": {}}})
	if _, ok := AccountTokenSaved(zero, nil, foreign); ok {
		t.Error("a zero modification time is no saved time")
	}
	// A locked store still lists: the time is known.
	locked, _ := New([]config.SecretSource{storeSrc}, timedProbe{acctProbe{t: t, locked: true}, map[string]time.Time{"GH_KEY": saved}})
	if got, ok := AccountTokenSaved(locked, nil, foreign); !ok || !got.Equal(saved) {
		t.Errorf("locked store: %v, %v", got, ok)
	}
	// nil chains do not panic.
	if _, ok := AccountTokenSaved(nil, nil, own); ok {
		t.Error("nil chains have a saved time")
	}
}
