package storerefs

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/secretstore"
)

func dataWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestReadAccountsDefaultToken(t *testing.T) {
	const (
		rows = `[{"name":"claude-box","provider":"claude","token_secret":"ACCT_CLAUDE_BOX_TOKEN"},{"name":"work","provider":"claude"}]`
		own  = `{"version":1,"token_secret":"ACCT_DEFAULT_TOKEN"}`
		comb = `{"version":1,"combined":true,"token_secret":"ACCT_CLAUDE_BOX_TOKEN"}`
	)
	box := account.Account{Name: "claude-box", Provider: "claude", TokenSecret: "ACCT_CLAUDE_BOX_TOKEN"}
	work := account.Account{Name: "work", Provider: "claude"}
	def := func(id string) account.Account {
		return account.Account{Name: account.Default, Provider: account.ProviderClaude, TokenSecret: id}
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []account.Account
	}{
		{"nothing", nil, nil},
		{"no pointer", map[string]string{"accounts.json": rows}, []account.Account{box, work}},
		{"default has a token", map[string]string{"accounts.json": rows, account.PersonalFile: own},
			[]account.Account{box, work, def("ACCT_DEFAULT_TOKEN")}},
		{"combined", map[string]string{"accounts.json": rows, account.PersonalFile: comb},
			[]account.Account{work, def("ACCT_CLAUDE_BOX_TOKEN")}},
		{"combined, no token", map[string]string{"accounts.json": rows, account.PersonalFile: `{"version":1,"combined":true}`},
			[]account.Account{work}},
		{"no accounts.json", map[string]string{account.PersonalFile: own}, []account.Account{def("ACCT_DEFAULT_TOKEN")}},
		{"unreadable accounts.json", map[string]string{"accounts.json": "{", account.PersonalFile: own},
			[]account.Account{def("ACCT_DEFAULT_TOKEN")}},
		{"bad personal file", map[string]string{"accounts.json": rows, account.PersonalFile: "{"}, []account.Account{box, work}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadAccounts(dataWith(t, tc.files)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ReadAccounts = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// default's token is one more store value that must not also sit in the
// environment, and one that alone puts the store in use.
func TestDefaultTokenRefs(t *testing.T) {
	accts := []account.Account{{Name: account.Default, Provider: "claude", TokenSecret: "ACCT_DEFAULT_TOKEN"}}
	cfg := config.Config{SecretSources: []config.SecretSource{{Type: "store"}}}
	st := entries{{ID: "ACCT_DEFAULT_TOKEN"}}
	env := func(string) (string, bool) { return "x", true }
	if got := PlaintextCopies(cfg, accts, st, env); !reflect.DeepEqual(got, []string{"ACCT_DEFAULT_TOKEN"}) {
		t.Errorf("PlaintextCopies = %v", got)
	}
	if got := Refs(config.Config{}, accts)["ACCT_DEFAULT_TOKEN"]; !reflect.DeepEqual(got, []string{"accounts/default.token_secret"}) {
		t.Errorf("Refs = %v", got)
	}
	if !AccountTokensStored(accts, st) {
		t.Error("AccountTokensStored = false")
	}
}

type entries []secretstore.Entry

func (e entries) List() ([]secretstore.Entry, error) { return e, nil }
