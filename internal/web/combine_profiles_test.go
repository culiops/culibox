package web

import (
	"encoding/json"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// combinedServer is acctServer with claude-box as init made it, a second
// account, and project "p" stored on claude-box, combined when said so.
func combinedServer(t *testing.T, combined bool) (*Server, *fakeStore) {
	t.Helper()
	s, _, _ := acctServer(t)
	for _, n := range []string{account.BoxAccount, "work"} {
		if _, err := s.Accounts.Create(account.Account{Name: n, Provider: account.ProviderClaude, TokenSecret: account.TokenID(n)}); err != nil {
			t.Fatal(err)
		}
	}
	st := newFakeStore()
	s.Profiles = NewProfileManager(nil, nil, "", nil, st, func([]config.AgentConfig) {})
	s.Profiles.SetAccounts(s.Accounts)
	if err := s.Profiles.Save(config.AgentConfig{Name: "p", Bin: "claude", Account: account.BoxAccount}); err != nil {
		t.Fatal(err)
	}
	if combined {
		if _, err := s.Accounts.RecordCombined(account.TokenID(account.BoxAccount)); err != nil {
			t.Fatal(err)
		}
	}
	return s, st
}

func storedAccount(t *testing.T, st *fakeStore, name string) string {
	t.Helper()
	p, ok := st.Get(name)
	if !ok {
		t.Fatalf("no project %q", name)
	}
	return p.Account
}

// Once combined, a project stored on claude-box is shown on default and is
// saved under its own string: an older build reads it, and the apps' needs hash
// is made with it.
func TestCombinedProjectShowsDefaultAndKeepsItsString(t *testing.T) {
	s, st := combinedServer(t, true)
	open := func() (acct, rev string) {
		t.Helper()
		w := doJSON(t, s.handleProfile, "GET", "/api/profiles/p", "")
		var doc struct{ Account, Rev string }
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return doc.Account, doc.Rev
	}
	if got := s.Profiles.Views()[0].Account; got != account.Default {
		t.Fatalf("the list shows account %q", got)
	}
	for i, sent := range []string{`"account":"default",`, `"account":"",`, ``} { // each form of the default choice
		acct, rev := open()
		if acct != account.Default {
			t.Fatalf("the editor gets account %q", acct)
		}
		w := putWithRev(t, s, "p", `{"name":"p",`+sent+`"bin":"claude","args":["--n`+string(rune('0'+i))+`"]}`, rev)
		if w.Code != 200 {
			t.Fatalf("save with %s: %d %s", sent, w.Code, w.Body)
		}
		if got := storedAccount(t, st, "p"); got != account.BoxAccount {
			t.Fatalf("save with %s: stored account %q", sent, got)
		}
	}
	_, rev := open()
	if w := putWithRev(t, s, "p", `{"name":"p","account":"work","bin":"claude"}`, rev); w.Code != 200 {
		t.Fatalf("another account: %d %s", w.Code, w.Body)
	}
	if got := storedAccount(t, st, "p"); got != "work" {
		t.Fatalf("another account chosen: stored %q", got)
	}
	_, rev = open()
	if w := putWithRev(t, s, "p", `{"name":"p","account":"","bin":"claude"}`, rev); w.Code != 200 || storedAccount(t, st, "p") != "" {
		t.Fatalf("back to default: %d, stored %q", w.Code, storedAccount(t, st, "p"))
	}
}

func TestUncombinedProjectAccountsAreAsBefore(t *testing.T) {
	s, st := combinedServer(t, false)
	if got := s.Profiles.Views()[0].Account; got != account.BoxAccount {
		t.Fatalf("shown account %q", got)
	}
	if err := s.Profiles.Save(config.AgentConfig{Name: "p", Bin: "claude"}); err != nil {
		t.Fatal(err)
	}
	if got := storedAccount(t, st, "p"); got != "" {
		t.Fatalf("default chosen before Combine: stored %q", got)
	}
}

// The rules of a named account (the command must be claude, no credential of the
// project's own) never applied to default, so a stored claude-box is free of
// them once it means default.
func TestCombinedProjectHasNoNamedAccountRules(t *testing.T) {
	own := config.AgentConfig{Name: "p", Bin: "claude", Account: account.BoxAccount, Secrets: []string{"CLAUDE_CODE_OAUTH_TOKEN"}}
	shell := config.AgentConfig{Name: "p", Bin: "bash", Account: account.BoxAccount}
	for _, p := range []config.AgentConfig{own, shell} {
		s, _ := combinedServer(t, false)
		if err := s.Profiles.Save(p); err == nil {
			t.Fatalf("bin %s on claude-box before Combine was saved", p.Bin)
		}
		s, st := combinedServer(t, true)
		if err := s.Profiles.Save(p); err != nil {
			t.Fatalf("bin %s: %v", p.Bin, err)
		}
		if got := storedAccount(t, st, "p"); got != account.BoxAccount {
			t.Fatalf("stored %q", got)
		}
	}
	s, _ := combinedServer(t, true)
	bad := own
	bad.Account = "work"
	if err := s.Profiles.Save(bad); err == nil {
		t.Fatal("an unrelated named account lost its rules")
	}
}

type keptFake struct {
	stores []box.KeptStoreView
	KeptService
}

func (k keptFake) KeptStores(string) []box.KeptStoreView { return k.stores }

// The kept folders' store names the account it is keyed with; the page shows
// what that account is now.
func TestKeptViewShowsTheAccountOfNow(t *testing.T) {
	for combined, want := range map[bool]string{false: account.BoxAccount, true: account.Default} {
		s, _ := combinedServer(t, combined)
		stores := []box.KeptStoreView{{Key: "aaaaaaaaaaaa", Profile: "p", Account: account.BoxAccount}, {Key: "bbbbbbbbbbbb", Profile: "p", Account: "work"}, {Key: "cccccccccccc", Profile: "p"}}
		s.Kept = keptFake{stores: stores}
		w := doJSON(t, s.handleProfile, "GET", "/api/profiles/p/kept", "")
		var got struct{ Stores []box.KeptStoreView }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Stores) != 3 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if got.Stores[0].Account != want || got.Stores[1].Account != "work" || got.Stores[2].Account != "" {
			t.Errorf("combined %v: accounts %q %q %q", combined, got.Stores[0].Account, got.Stores[1].Account, got.Stores[2].Account)
		}
	}
}
