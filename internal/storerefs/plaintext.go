package storerefs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/secretstore"
)

// StoreIDs lists the ids in the store. Satisfied by *secretstore.Store.
type StoreIDs interface {
	List() ([]secretstore.Entry, error)
}

// PlaintextCopies returns, sorted, the secret names that a store secret_source
// serves (an agent's secrets entry or an account's token_secret whose value is
// in the store) and that are also set non-empty in the environment lookupEnv
// reads: a copy the store's encryption does not protect. Names only. The
// daemon passes os.LookupEnv once at start, so it reports its own environment
// as of then; doctor passes the environment it runs in, which can differ.
func PlaintextCopies(cfg config.Config, accts []account.Account, st StoreIDs, lookupEnv func(string) (string, bool)) []string {
	if !HasSource(cfg) {
		return nil
	}
	ents, err := st.List()
	if err != nil {
		return nil
	}
	stored := map[string]bool{}
	for _, e := range ents {
		stored[e.ID] = true
	}
	var out []string
	for name := range SecretNameRefs(cfg, accts) {
		if !stored[name] {
			continue
		}
		if v, ok := lookupEnv(name); ok && v != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// ReadAccounts reads accounts.json from the data dir without opening the
// account store (which would re-provision every account). A missing or
// unreadable file means no accounts: list only uses it to show references.
// As the store does, it leaves out a combined claude-box; default is added
// when it has a token (account.PersonalFile).
func ReadAccounts(dataDir string) []account.Account {
	p := account.ReadPersonal(dataDir)
	list := slices.DeleteFunc(readAccountsFile(dataDir), func(a account.Account) bool { return p.Canonical(a.Name) != a.Name })
	if p.TokenSecret != "" {
		list = append(list, account.Account{Name: account.Default, Provider: account.ProviderClaude, TokenSecret: p.TokenSecret})
	}
	return list
}

func readAccountsFile(dataDir string) []account.Account {
	b, err := os.ReadFile(filepath.Join(dataDir, "accounts.json"))
	if err != nil {
		return nil
	}
	var list []account.Account
	if json.Unmarshal(b, &list) != nil {
		return nil
	}
	return list
}
