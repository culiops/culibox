package launcher

import (
	"errors"
	"sort"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/credref"
)

// The classes CatalogToken reports when it has no token: the same texts as
// modelcatalog.ClassNoAccountToken and ClassStoreLocked (launcher does not
// import that package; the modelcatalog tests pin the same texts).
const (
	catalogClassNoToken = "no_account_token"
	catalogClassLocked  = "store_locked"
)

// accountLister is the optional part of an AccountResolver that lists accounts
// (account.Store does).
type accountLister interface {
	List() []account.Resolved
}

// The real account store must satisfy the lister: if account.Store.List is renamed
// or changes shape, this stops the build instead of CatalogToken silently
// answering no_account_token forever.
var _ accountLister = (*account.Store)(nil)

// CatalogToken gives the daily models check a token to list models with: the
// token of the first claude account, by name, that has one saved. An account
// with no token_secret (inherit-personal, the default login) and a Codex
// account are skipped. With no token it says why, as a class and never a
// message: store_locked when some account's token sits in a store that is
// locked, else no_account_token. The token is read the way a spawn reads it
// (secret_sources chain first, then the account's own store id) and is returned
// to the caller only; it is never logged here.
func (l *AgentLauncher) CatalogToken() (token string, class string) {
	l.mu.RLock()
	r := l.accounts
	l.mu.RUnlock()
	lister, ok := r.(accountLister)
	if !ok {
		return "", catalogClassNoToken
	}
	list := lister.List()
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	locked := false
	for _, a := range list {
		if a.IsDefault || a.Name == account.Default || a.Provider != account.ProviderClaude || a.TokenSecret == "" {
			continue
		}
		v, found, err := l.resolveAccountToken(a.Account)
		switch {
		case errors.Is(err, credref.ErrLocked):
			locked = true
		case err == nil && found && v != "":
			return v, ""
		}
	}
	if locked {
		return "", catalogClassLocked
	}
	return "", catalogClassNoToken
}
