package launcher

import (
	"errors"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
)

func TestHeadlessCapability(t *testing.T) {
	for bin, want := range map[string]bool{
		"/usr/local/bin/claude": true, "claude": true,
		"/usr/bin/codex": false, "": false, "/bin/bash": false,
	} {
		if got := Headless(bin); got != want {
			t.Errorf("Headless(%q) = %v, want %v", bin, got, want)
		}
	}
}

// headlessProject is a project that carries everything Build would add (env,
// secrets, args, options): HeadlessAuth must hand back none of it.
func headlessProject(acct string, secrets ...string) config.AgentConfig {
	return config.AgentConfig{
		Name: "p", Bin: "/usr/local/bin/claude", Base: "clean", Account: acct,
		Env:     map[string]string{"AWS_PROFILE": "prod", "GH_TOKEN": "gh-literal"},
		Secrets: secrets,
		Args:    []string{"--permission-mode", "bypassPermissions"},
	}
}

func TestHeadlessAuthNamedAccountOnlyToken(t *testing.T) {
	acct := workAcct("/d")
	acct.TokenSecret = account.TokenID("work")
	l := New([]config.AgentConfig{headlessProject("work", "GITHUB_PAT")},
		fakeResolver{vals: map[string]string{"GITHUB_PAT": "ghp-x"}}, nil)
	l.SetAccounts(fakeAccounts{"work": acct})
	l.SetAccountTokenStore(fakeResolver{vals: map[string]string{account.TokenID("work"): "sk-work"}})
	env, err := l.HeadlessAuth("p")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{account.TokenEnv + "=sk-work"}; !slices.Equal(env, want) {
		t.Fatalf("env = %q, want only %q", env, want)
	}
}

func TestHeadlessAuthDefaultAccount(t *testing.T) {
	t.Setenv(account.TokenEnv, "the-daemon-login") // never the daemon's own login
	// The project's own secrets carry the token: it counts.
	l := New([]config.AgentConfig{headlessProject("", "GITHUB_PAT", account.TokenEnv)},
		fakeResolver{vals: map[string]string{"GITHUB_PAT": "ghp-x", account.TokenEnv: "sk-project"}}, nil)
	l.SetAccounts(fakeAccounts{})
	env, err := l.HeadlessAuth("p")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{account.TokenEnv + "=sk-project"}; !slices.Equal(env, want) {
		t.Fatalf("env = %q, want only %q", env, want)
	}

	// No token in the project's secrets: the default login does not count.
	l = New([]config.AgentConfig{headlessProject("", "GITHUB_PAT")},
		fakeResolver{vals: map[string]string{"GITHUB_PAT": "ghp-x"}}, nil)
	if env, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadlessToken) || env != nil {
		t.Fatalf("env %q err %v, want ErrNoHeadlessToken", env, err)
	}

	// Named in the secrets but resolving to nothing: no token either.
	l = New([]config.AgentConfig{headlessProject("", account.TokenEnv)}, fakeResolver{}, nil)
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadlessToken) {
		t.Fatalf("err %v, want ErrNoHeadlessToken", err)
	}
}

func TestHeadlessAuthNoToken(t *testing.T) {
	// A named account signed in by login (no token secret) has nothing for
	// unattended runs.
	l := New([]config.AgentConfig{headlessProject("work")}, fakeResolver{}, nil)
	l.SetAccounts(fakeAccounts{"work": workAcct("/d")})
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadlessToken) {
		t.Fatalf("login-only account: err %v, want ErrNoHeadlessToken", err)
	}
	// A pasted-token account with no token saved.
	acct := workAcct("/d")
	acct.TokenSecret = account.TokenID("work")
	l.SetAccounts(fakeAccounts{"work": acct})
	l.SetAccountTokenStore(fakeResolver{vals: map[string]string{}})
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadlessToken) {
		t.Fatalf("no saved token: err %v, want ErrNoHeadlessToken", err)
	}
}

func TestHeadlessAuthRefusals(t *testing.T) {
	acct := workAcct("/d")
	acct.TokenSecret = account.TokenID("work")
	l := New([]config.AgentConfig{headlessProject("work")}, fakeResolver{}, nil)
	l.SetAccounts(fakeAccounts{"work": acct})
	l.SetAccountTokenStore(errResolver{credref.ErrLocked})
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("locked store: err %v, want ErrStoreLocked", err)
	}
	if _, err := l.HeadlessAuth("nope"); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("unknown project: err %v, want ErrUnknownAgent", err)
	}
	cx := headlessProject("")
	cx.Bin = "/usr/bin/codex"
	l = New([]config.AgentConfig{cx}, fakeResolver{}, nil)
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadless) {
		t.Fatalf("codex project: err %v, want ErrNoHeadless", err)
	}
}

// A project whose named account is gone says so (account.ErrUnknown), so the
// runner can point at Accounts.
func TestHeadlessAuthAccountGone(t *testing.T) {
	l := New([]config.AgentConfig{headlessProject("gone")}, fakeResolver{}, nil)
	l.SetAccounts(fakeAccounts{})
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, account.ErrUnknown) {
		t.Fatalf("err %v, want account.ErrUnknown", err)
	}
}
