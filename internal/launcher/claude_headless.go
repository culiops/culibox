package launcher

import (
	"errors"
	"fmt"
	"slices"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/secretstore"
)

// This file is the launcher's `headless` capability (one-agent rule: a named
// capability in a Claude-named file, not an "is Claude" gate in generic code).
// An app's agent step (internal/apps/runner) runs one unattended prompt in a
// throwaway box; it takes from the project only the account's token.

var (
	// ErrNoHeadlessToken: the project's account has nothing an unattended run
	// can sign in with (D17). The words are the card's.
	ErrNoHeadlessToken = errors.New("this project's account has no token for unattended runs")
	// ErrNoHeadless: the project's agent cannot run an unattended prompt.
	ErrNoHeadless = errors.New("this project's agent cannot run unattended")
)

// Headless is the capability "this agent binary runs one prompt unattended
// (-p) with a JSON result stream and a JSON-schema output". Claude only:
// enable it for another CLI when it has both.
func Headless(bin string) bool { return IsClaudeBin(bin) }

// HeadlessAuth returns the env an unattended agent step of the project gets
// to sign in: only account.TokenEnv, never the project's env, secrets, args or
// options (Build adds those; an app step runs a pinned config, R7). A named
// account gives its own token. A project on the default account gives the one
// its own secrets carry under account.TokenEnv when they name it, else the
// default account's box token: the daemon's login never reaches a step. A
// default project that signs Claude in another way (an env value or a secret
// claudeCredentialEnv names) gets neither, since the box token would change who
// is billed. No token is ErrNoHeadlessToken; a locked or unavailable store is
// ErrStoreLocked / ErrStoreUnavailable, as in Build.
func (l *AgentLauncher) HeadlessAuth(project string) ([]string, error) {
	v, err := l.headlessToken(project, resolveValue)
	if err != nil {
		return nil, err
	}
	return []string{account.TokenEnv + "=" + v}, nil
}

// HeadlessReady is HeadlessAuth's answer without the token: nil when an
// unattended agent step of the project would get one. It asks the secret
// sources whether the token is there (secretchain.Chain.Check) and decrypts
// nothing, so a read that runs often (the apps cards, the Library's fits)
// costs no store decrypt. A resolver that cannot answer that is read by value.
func (l *AgentLauncher) HeadlessReady(project string) error {
	_, err := l.headlessToken(project, checkPresent)
	return err
}

// secretPresence is the optional part of a SecretResolver that says whether a
// name resolves to a value without reading a stored one
// (secretchain.Chain.CheckFilled: an empty env or file value is absent).
type secretPresence interface {
	CheckFilled(name string) (secretchain.Presence, error)
}

// tokenRead reads one secret for headlessToken: its value (or, for a presence
// check, a stand-in), whether it is there, and the source's error.
type tokenRead func(r SecretResolver, name string) (string, bool, error)

func resolveValue(r SecretResolver, name string) (string, bool, error) { return r.Resolve(name) }

func checkPresent(r SecretResolver, name string) (string, bool, error) {
	pc, ok := r.(secretPresence)
	if !ok {
		return r.Resolve(name)
	}
	p, err := pc.CheckFilled(name)
	switch {
	case err != nil:
		return "", false, err
	case p == secretchain.StoredLocked:
		return "", false, credref.ErrLocked
	case p == secretchain.StoredUnavailable:
		return "", false, &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "the store's key could not be read"}
	}
	return "present", p == secretchain.Present, nil
}

// headlessToken is HeadlessAuth's rules with read doing the reading.
func (l *AgentLauncher) headlessToken(project string, read tokenRead) (string, error) {
	cfg, ok := l.agent(project)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownAgent, project)
	}
	if !Headless(cfg.Bin) {
		return "", ErrNoHeadless
	}
	acct, err := l.AccountFor(SpawnSpec{Agent: project})
	if err != nil {
		return "", err
	}
	var v string
	var have bool
	switch {
	case acct.IsDefault && slices.Contains(cfg.Secrets, account.TokenEnv):
		v, have, err = read(l.secrets, account.TokenEnv)
		if err != nil {
			if locked := storeLocked(account.TokenEnv, err); locked != nil {
				return "", locked
			}
			return "", fmt.Errorf("launcher: project %q: resolving %s: %w", project, account.TokenEnv, err)
		}
	case acct.IsDefault && (hasCredential(cfg.Env) || slices.ContainsFunc(cfg.Secrets, claudeCredentialEnv)):
		return "", ErrNoHeadlessToken
	case acct.Provider == account.ProviderCodex:
		return "", ErrNoHeadless
	case acct.TokenSecret == "":
		return "", ErrNoHeadlessToken
	default:
		v, have, err = l.readAccountToken(acct.Account, read)
		if err != nil {
			if locked := storeLocked(acct.TokenSecret, err); locked != nil {
				return "", locked
			}
			return "", fmt.Errorf("launcher: account %q: resolving token secret %s: %w", acct.Name, acct.TokenSecret, err)
		}
	}
	if !have || v == "" {
		return "", ErrNoHeadlessToken
	}
	return v, nil
}
