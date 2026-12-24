package launcher

import (
	"errors"
	"slices"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
)

// WaitsForStore reports whether a start of spec needs a value the locked
// credential store holds: a secret of the project, or its account's token. It
// decrypts nothing. Only what Build refuses for is asked: a Host start on the
// default account goes on without the token.
func (l *AgentLauncher) WaitsForStore(spec SpawnSpec) bool {
	cfg, ok := l.agent(spec.Agent)
	if !ok {
		return false
	}
	for _, name := range cfg.Secrets {
		if _, _, err := checkPresent(l.secrets, name); errors.Is(err, credref.ErrLocked) {
			return true
		}
	}
	acct, err := l.AccountFor(spec)
	if err != nil || acct.TokenSecret == "" {
		return false
	}
	if acct.IsDefault && (spec.Runtime != config.RuntimeBox || !HasLoginStatus(cfg.Bin) ||
		hasCredential(cfg.Env) || slices.ContainsFunc(cfg.Secrets, claudeCredentialEnv)) {
		return false
	}
	_, _, err = l.readAccountToken(acct.Account, checkPresent)
	return errors.Is(err, credref.ErrLocked)
}
