package main

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/culiops/culibox/internal/account"
)

// The plaintext-copy check at start looks at every token the accounts read:
// default's too once it has one.
func TestTokenAccounts(t *testing.T) {
	data := t.TempDir()
	s, err := account.Open(filepath.Join(data, "accounts.json"), data, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	work := account.Account{Name: "work", Provider: account.ProviderClaude, TokenSecret: account.TokenID("work")}
	if _, err := s.Create(work); err != nil {
		t.Fatal(err)
	}
	if got := tokenAccounts(s.List()); !reflect.DeepEqual(got, []account.Account{work}) {
		t.Fatalf("without a token on default: %+v", got)
	}
	def, err := s.SetDefaultToken(account.TokenID(account.Default))
	if err != nil {
		t.Fatal(err)
	}
	if got := tokenAccounts(s.List()); !reflect.DeepEqual(got, []account.Account{def.Account, work}) {
		t.Fatalf("with a token on default: %+v", got)
	}
}
