package launcher

import (
	"sort"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
)

// listedAccounts is fakeAccounts that can also be listed, as account.Store can.
type listedAccounts struct{ fakeAccounts }

func (l listedAccounts) List() []account.Resolved {
	out := []account.Resolved{account.DefaultResolved("/home/u/.claude")}
	names := make([]string, 0, len(l.fakeAccounts))
	for n := range l.fakeAccounts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, l.fakeAccounts[n])
	}
	return out
}

func catalogAcct(name, provider, tokenSecret string) account.Resolved {
	return account.Resolved{Account: account.Account{Name: name, Provider: provider, TokenSecret: tokenSecret, InheritPersonal: tokenSecret == ""}, ConfigDir: "/d/" + name}
}

func catalogLauncher(accts fakeAccounts, chain map[string]string, store SecretResolver) *AgentLauncher {
	l := New([]config.AgentConfig{{Name: "c", Bin: "/usr/bin/claude", Base: "clean"}}, fakeResolver{vals: chain}, nil)
	l.SetAccounts(listedAccounts{accts})
	if store != nil {
		l.SetAccountTokenStore(store)
	}
	return l
}

func TestCatalogToken(t *testing.T) {
	accts := fakeAccounts{
		"a":  catalogAcct("a", account.ProviderClaude, ""),                    // inherit-personal: no secret
		"aa": catalogAcct("aa", account.ProviderCodex, account.TokenID("aa")), // a Codex login is not asked
		"b":  catalogAcct("b", account.ProviderClaude, account.TokenID("b")),  // the one that resolves
		"c":  catalogAcct("c", account.ProviderClaude, account.TokenID("c")),  // later by name: never reached
	}
	store := fakeResolver{vals: map[string]string{
		account.TokenID("aa"): "tok-CODEX", account.TokenID("b"): "tok-B", account.TokenID("c"): "tok-C",
	}}
	l := catalogLauncher(accts, nil, store)
	if tok, class := l.CatalogToken(); tok != "tok-B" || class != "" {
		t.Fatalf("CatalogToken = (%q, %q), want b's token and no class", tok, class)
	}

	// The secret_sources chain wins over the store, as for a spawn.
	l = catalogLauncher(accts, map[string]string{account.TokenID("b"): "tok-CHAIN"}, store)
	if tok, _ := l.CatalogToken(); tok != "tok-CHAIN" {
		t.Fatalf("token = %q, want the chain's", tok)
	}

	// A locked store is store_locked, and no token comes back.
	l = catalogLauncher(accts, nil, errResolver{credref.ErrLocked})
	if tok, class := l.CatalogToken(); tok != "" || class != "store_locked" {
		t.Fatalf("locked: (%q, %q), want (\"\", store_locked)", tok, class)
	}

	// A first account whose token is missing does not stop a later one.
	l = catalogLauncher(accts, nil, fakeResolver{vals: map[string]string{account.TokenID("c"): "tok-C"}})
	if tok, _ := l.CatalogToken(); tok != "tok-C" {
		t.Fatalf("token = %q, want c's (b has none saved)", tok)
	}

	// Nothing usable: only an inherit-personal account and a Codex one.
	l = catalogLauncher(fakeAccounts{"a": accts["a"], "aa": accts["aa"]}, nil, store)
	if tok, class := l.CatalogToken(); tok != "" || class != "no_account_token" {
		t.Fatalf("none: (%q, %q), want (\"\", no_account_token)", tok, class)
	}

	// No account resolver, or one that cannot be listed: nothing to offer.
	bare := New([]config.AgentConfig{{Name: "c", Bin: "/usr/bin/claude", Base: "clean"}}, fakeResolver{}, nil)
	if tok, class := bare.CatalogToken(); tok != "" || class != "no_account_token" {
		t.Fatalf("no resolver: (%q, %q)", tok, class)
	}
	bare.SetAccounts(accts)
	if tok, class := bare.CatalogToken(); tok != "" || class != "no_account_token" {
		t.Fatalf("unlistable resolver: (%q, %q)", tok, class)
	}
}

// The class strings are the modelcatalog ones; launcher does not import that
// package, so this pins the two texts.
func TestCatalogTokenClassTexts(t *testing.T) {
	if catalogClassNoToken != "no_account_token" || catalogClassLocked != "store_locked" {
		t.Fatalf("classes %q %q", catalogClassNoToken, catalogClassLocked)
	}
}

// default with a box token is asked like any claude account, in name order.
func TestCatalogTokenDefaultAccount(t *testing.T) {
	def := account.DefaultResolved("/home/u/.claude")
	def.TokenSecret = account.TokenID(account.Default)
	l := catalogLauncher(nil, nil, fakeResolver{vals: map[string]string{def.TokenSecret: "tok-DEF"}})
	l.SetAccounts(defaultListed{def})
	if tok, class := l.CatalogToken(); tok != "tok-DEF" || class != "" {
		t.Fatalf("CatalogToken = (%q, %q), want default's token", tok, class)
	}
	l.SetAccountTokenStore(errResolver{credref.ErrLocked})
	if tok, class := l.CatalogToken(); tok != "" || class != "store_locked" {
		t.Fatalf("locked: (%q, %q), want store_locked", tok, class)
	}
}

type defaultListed struct{ def account.Resolved }

func (d defaultListed) Resolve(string) (account.Resolved, error) { return d.def, nil }
func (d defaultListed) List() []account.Resolved                 { return []account.Resolved{d.def} }
