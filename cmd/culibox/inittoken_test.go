package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/secretstore"
)

const (
	tokTest   = "sk-ant-oat01-TESTTOKEN"
	tokPass   = "correct horse battery"
	tokAcctID = "ACCT_CLAUDE_BOX_TOKEN"
	tokDefID  = "ACCT_DEFAULT_TOKEN"
)

// tokFix is the seams step 6 runs through: a fake keeper, a no-echo reader that
// hands out scripted answers (and fails once they run out, like a closed
// terminal), and a recorder for run.
type tokFix struct {
	t       *testing.T
	dataDir string
	k       *secretstore.FakeKeeper
	reads   []string
	nReads  int
	runs    [][]string
	runErr  error
	// storedNow is what the last run said: the token was stored in that run.
	storedNow bool
}

func newTokFix(t *testing.T, linux bool, reads ...string) *tokFix {
	t.Helper()
	home := initHome(t)
	dataDir := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return &tokFix{t: t, dataDir: dataDir, k: secretstore.NewFakeKeeper(linux), reads: reads}
}

func (f *tokFix) deps() initDeps {
	goos := "darwin"
	if f.k.NeedsPassphrase() {
		goos = "linux"
	}
	return initDeps{
		goos: goos,
		run: func(name string, args ...string) error {
			f.runs = append(f.runs, append([]string{name}, args...))
			return f.runErr
		},
		readSecret: func() ([]byte, error) {
			f.nReads++
			if len(f.reads) == 0 {
				return nil, errors.New("closed")
			}
			r := f.reads[0]
			f.reads = f.reads[1:]
			return []byte(r), nil
		},
		newKeeper: func(string) secretstore.Keeper { return f.k },
	}
}

func (f *tokFix) store() *secretstore.Store { return secretstore.Open(f.dataDir, f.k, nil) }

func (f *tokFix) accountsPath() string { return filepath.Join(f.dataDir, "accounts.json") }

// run answers the step's yes/no questions with in and returns what it printed.
func (f *tokFix) run(in string, cfg config.Config) (name string, ok bool, out string) {
	f.t.Helper()
	var b bytes.Buffer
	name, f.storedNow, ok = initTokenStep(newTestUI(in, &b), cfg, f.dataDir, f.deps())
	noToken(f.t, b.String())
	return name, ok, b.String()
}

// seed makes a store holding the token and an init-shaped claude-box account.
func (f *tokFix) seed(pass string) {
	f.t.Helper()
	var p []byte
	if f.k.NeedsPassphrase() {
		p = []byte(pass)
	}
	st := f.store()
	if err := st.Init(p, "t"); err != nil {
		f.t.Fatal(err)
	}
	if err := st.Set(tokAcctID, []byte("sk-ant-oat01-OLDOLD"), "t"); err != nil {
		f.t.Fatal(err)
	}
	f.createAccount(account.Account{Name: "claude-box", Provider: account.ProviderClaude, TokenSecret: tokAcctID})
}

func (f *tokFix) createAccount(a account.Account) {
	f.t.Helper()
	as, err := account.Open(f.accountsPath(), f.dataDir, filepath.Join(f.dataDir, "..", "claude-default"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer as.Close()
	if _, err := as.Create(a); err != nil {
		f.t.Fatal(err)
	}
}

func (f *tokFix) account() (account.Account, bool) {
	f.t.Helper()
	as, err := account.Open(f.accountsPath(), f.dataDir, filepath.Join(f.dataDir, "..", "claude-default"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer as.Close()
	r, err := as.Resolve("claude-box")
	if err != nil {
		return account.Account{}, false
	}
	return r.Account, true
}

// wantDefault checks that default points at id and the store holds want there.
func (f *tokFix) wantDefault(id, want string) {
	f.t.Helper()
	if got := account.ReadPersonal(f.dataDir).TokenSecret; got != id {
		f.t.Fatalf("default points at %q, want %q", got, id)
	}
	got, err := f.store().Get(id)
	if err != nil || string(got) != want {
		f.t.Fatalf("stored under %s = %q, %v; want %q", id, got, err, want)
	}
	b, _ := os.ReadFile(filepath.Join(f.dataDir, account.PersonalFile))
	noToken(f.t, string(b))
}

func (f *tokFix) wantNoAccountsFile() {
	f.t.Helper()
	if _, err := os.Stat(f.accountsPath()); !errors.Is(err, os.ErrNotExist) {
		f.t.Fatalf("accounts.json exists: %v", err)
	}
}

// combine records the combination of an init-made claude-box, default pointing
// at id.
func (f *tokFix) combine(id string) {
	f.t.Helper()
	as, err := account.Open(f.accountsPath(), f.dataDir, filepath.Join(f.dataDir, "..", "claude-default"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer as.Close()
	if _, err := as.RecordCombined(id); err != nil {
		f.t.Fatal(err)
	}
}

// noToken fails when the token (or any part of it) was printed.
func noToken(t *testing.T, s string) {
	t.Helper()
	for _, bad := range []string{tokTest, "TESTTOKEN"} {
		if strings.Contains(s, bad) {
			t.Fatalf("the token was printed (%q) in:\n%s", bad, s)
		}
	}
}

func (f *tokFix) wantToken(want string) {
	f.t.Helper()
	got, err := f.store().Get(tokAcctID)
	if err != nil || string(got) != want {
		f.t.Fatalf("stored token = %q, %v; want %q", got, err, want)
	}
}

func (f *tokFix) wantLinked() {
	f.t.Helper()
	a, ok := f.account()
	if !ok || a.TokenSecret != account.TokenID("claude-box") || a.Provider != account.ProviderClaude || a.InheritPersonal {
		f.t.Fatalf("account = %+v, %v", a, ok)
	}
	b, _ := os.ReadFile(f.accountsPath())
	noToken(f.t, string(b))
}

func TestTokenStepFreshDarwin(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "" || !f.storedNow {
		t.Fatalf("got %q,%v,%v: %s", name, f.storedNow, ok, out)
	}
	f.wantDefault(tokDefID, tokTest)
	f.wantNoAccountsFile()
	if len(f.runs) != 0 {
		t.Fatalf("setup-token ran after n: %v", f.runs)
	}
	if !strings.Contains(out, "== step 1/8: Claude token") || !strings.HasSuffix(strings.TrimSpace(out), "done") {
		t.Fatalf("out=%s", out)
	}
	for _, want := range []string{initTokenWhy, "Sign in with the Claude account you use in your terminal. Sessions on Host keep your own login; they use this token only when that login has ended.",
		"the token is in the encrypted store as ACCT_DEFAULT_TOKEN; the default account uses it",
		"if culibox serve is already running, restart it so it picks up the token"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in: %s", want, out)
		}
	}
	if strings.Contains(out, initTokenWhyHost) || strings.Contains(out, "claude-box") {
		t.Fatalf("a fresh install has no claude-box: %s", out)
	}
	if f.store().Status().PassphraseMode || f.nReads != 1 {
		t.Fatalf("darwin must not ask a passphrase (reads=%d)", f.nReads)
	}
	if !strings.Contains(out, initStoreKeychain) || strings.Contains(out, "Passphrase") {
		t.Fatalf("darwin says the Keychain holds the key and asks no passphrase: %s", out)
	}
}

// A re-run on a fresh-style install: the kept token is not touched, a replaced
// one needs no restart since default already points at it.
func TestTokenStepRerunOnDefaultAsksToReplace(t *testing.T) {
	f := newTokFix(t, false, tokTest, tokTest+"2")
	if _, ok, out := f.run("y\nn\n", config.Config{}); !ok {
		t.Fatal(out)
	}
	name, ok, out := f.run("\n", config.Config{})
	if !ok || name != "" || f.storedNow || f.nReads != 1 ||
		!strings.Contains(out, "Replace the token? [y/N]") ||
		!strings.Contains(out, "already done: the default account with its token in the store") {
		t.Fatalf("got %q,%v reads=%d: %s", name, ok, f.nReads, out)
	}
	f.wantDefault(tokDefID, tokTest)
	wantWhyBeforeReplace(t, out)
	name, ok, out = f.run("y\nn\n", config.Config{})
	if !ok || name != "" || !f.storedNow || strings.Contains(out, "restart") {
		t.Fatalf("got %q,%v,%v: %s", name, f.storedNow, ok, out)
	}
	f.wantDefault(tokDefID, tokTest+"2")
	f.wantNoAccountsFile()
}

// Saving on default says whose token it is meant to be, also on a replace.
func wantWhyBeforeReplace(t *testing.T, out string) {
	t.Helper()
	why, ask := strings.Index(out, initTokenWhyDefault), strings.Index(out, "Replace the token?")
	if why < 0 || ask < why {
		t.Fatalf("the sign-in sentence comes before the question:\n%s", out)
	}
}

func TestTokenStepPointerWithoutAStoredValueIsNotDone(t *testing.T) {
	f := newTokFix(t, false, tokTest, tokTest)
	if _, ok, out := f.run("y\nn\n", config.Config{}); !ok {
		t.Fatal(out)
	}
	if err := f.store().Remove(tokDefID, "t"); err != nil {
		t.Fatal(err)
	}
	_, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || strings.Contains(out, "Replace") || !strings.Contains(out, initTokenAsk) {
		t.Fatalf("got %v: %s", ok, out)
	}
	f.wantDefault(tokDefID, tokTest)
}

// Combined: the token is replaced where default points, which may be the id
// claude-box had.
func TestTokenStepCombinedReplacesAtThePointer(t *testing.T) {
	for _, id := range []string{tokAcctID, tokDefID} {
		t.Run(id, func(t *testing.T) {
			f := newTokFix(t, false, tokTest)
			f.seed("")
			if err := f.store().Set(tokDefID, []byte("sk-ant-oat01-OLDOLD"), "t"); err != nil {
				t.Fatal(err)
			}
			f.combine(id)
			before, _ := os.ReadFile(f.accountsPath())
			name, ok, out := f.run("y\nn\n", config.Config{})
			if !ok || name != "" || !strings.Contains(out, "Replace the token?") || strings.Contains(out, "restart") {
				t.Fatalf("got %q,%v: %s", name, ok, out)
			}
			f.wantDefault(id, tokTest)
			wantWhyBeforeReplace(t, out)
			after, _ := os.ReadFile(f.accountsPath())
			if !bytes.Equal(before, after) || !account.ReadPersonal(f.dataDir).Combined {
				t.Fatalf("accounts.json or the Combine record changed:\n%s\n%s", before, after)
			}
		})
	}
}

// An init-made claude-box with the inherit tick on is still init's: its token is
// replaced there.
func TestTokenStepInheritingBoxAccountKeepsItsToken(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.createAccount(account.Account{Name: "claude-box", Provider: account.ProviderClaude, TokenSecret: tokAcctID, InheritPersonal: true})
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "claude-box" || !strings.Contains(out, initTokenWhyHost) {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	f.wantToken(tokTest)
	if p := account.ReadPersonal(f.dataDir); p.TokenSecret != "" {
		t.Fatalf("default got a token: %+v", p)
	}
}

func TestTokenStepNamesAgentsOnAnotherAccount(t *testing.T) {
	cfg := config.Config{Agents: []config.AgentConfig{
		{Name: "claude", Bin: "claude"},
		{Name: "work", Bin: "/opt/bin/claude", Account: "work-acct"},
		{Name: "mine", Bin: "claude", Account: "default"},
		{Name: "codex", Bin: "codex", Account: "codex-acct"},
	}}
	f := newTokFix(t, false, tokTest)
	_, ok, out := f.run("y\nn\n", cfg)
	if !ok || !strings.Contains(out, "agent work signs in with account work-acct, not with the token just saved") {
		t.Fatalf("got %v: %s", ok, out)
	}
	if n := strings.Count(out, "not with the token just saved"); n != 1 {
		t.Fatalf("%d lines: %s", n, out)
	}
}

// On a combined install claude-box is default: no line for it.
func TestTokenStepCombinedBoxIsNotAnotherAccount(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	f.combine(tokAcctID)
	_, ok, out := f.run("y\nn\n", config.Config{Agents: []config.AgentConfig{{Name: "claude", Bin: "claude", Account: "claude-box"}}})
	if !ok || strings.Contains(out, "not with the token just saved") {
		t.Fatalf("got %v: %s", ok, out)
	}
}

// The value is stored first; a pointer that cannot be written says so.
func TestTokenStepPointerWriteFailureStops(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	// A folder cannot be replaced by the file, nor kept aside over another one.
	for _, p := range []string{account.PersonalFile, account.PersonalFile + ".bad"} {
		if err := os.MkdirAll(filepath.Join(f.dataDir, p, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	name, ok, out := f.run("y\nn\n", config.Config{})
	if ok || name != "" || !strings.Contains(out, "stopped: the token is stored as ACCT_DEFAULT_TOKEN but the default account could not be set to use it (") ||
		!strings.Contains(out, "run culibox init again") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if has, err := storeHasID(f.store(), tokDefID); err != nil || !has {
		t.Fatalf("the value is stored first: %v %v", has, err)
	}
}

func TestTokenStepRunsSetupToken(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	name, ok, out := f.run("y\n\n", config.Config{})
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if len(f.runs) != 1 || strings.Join(f.runs[0], " ") != "claude setup-token" {
		t.Fatalf("runs = %v", f.runs)
	}
	f.wantDefault(tokDefID, tokTest)
}

func TestTokenStepSetupTokenUsesTheClaudeAgentBin(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	cfg := config.Config{Agents: []config.AgentConfig{{Name: "codex", Bin: "/x/codex"}, {Name: "claude", Bin: "/opt/bin/claude"}}}
	if _, ok, out := f.run("y\n\n", cfg); !ok {
		t.Fatalf("out=%s", out)
	}
	if len(f.runs) != 1 || strings.Join(f.runs[0], " ") != "/opt/bin/claude setup-token" {
		t.Fatalf("runs = %v", f.runs)
	}
}

func TestTokenStepSetupTokenFailureStillOffersThePaste(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.runErr = errors.New("exit status 1")
	_, ok, out := f.run("y\n\n", config.Config{})
	if !ok {
		t.Fatal(out)
	}
	if !strings.Contains(out, "setup-token") || !strings.Contains(out, "exit status 1") {
		t.Fatalf("the failure must be said: %s", out)
	}
	f.wantDefault(tokDefID, tokTest)
}

func TestTokenStepAlreadyDone(t *testing.T) {
	f := newTokFix(t, false)
	f.seed("")
	before, _ := f.store().List()
	time.Sleep(10 * time.Millisecond)
	name, ok, out := f.run("\n", config.Config{})
	if !ok || name != "claude-box" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if !strings.Contains(out, "Replace the token? [y/N]") || !strings.Contains(out, "already done") || strings.Contains(out, initTokenWhyDefault) {
		t.Fatalf("out=%s", out)
	}
	after, _ := f.store().List()
	if f.storedNow {
		t.Fatal("a kept token was not stored in this run")
	}
	if len(after) != 1 || !after[0].Updated.Equal(before[0].Updated) || f.nReads != 0 || len(f.runs) != 0 {
		t.Fatalf("a kept token must not be touched: reads=%d runs=%v", f.nReads, f.runs)
	}
	f.wantToken("sk-ant-oat01-OLDOLD")
}

func TestTokenStepAlreadyDoneEOFKeeps(t *testing.T) {
	f := newTokFix(t, false)
	f.seed("")
	name, ok, out := f.run("", config.Config{})
	if !ok || name != "claude-box" || !strings.Contains(out, "already done") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
}

func TestTokenStepReplace(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "claude-box" || !f.storedNow {
		t.Fatalf("got %q,%v,%v: %s", name, f.storedNow, ok, out)
	}
	f.wantToken(tokTest)
	f.wantLinked()
	if strings.Contains(out, "already done") {
		t.Fatalf("a replaced token is done, not already done: %s", out)
	}
}

func TestTokenStepAlreadyDoneWhileLockedNeverUnlocks(t *testing.T) {
	f := newTokFix(t, true)
	f.seed(tokPass) // the keeper is locked after Init
	name, ok, out := f.run("\n", config.Config{})
	if !ok || name != "claude-box" || !strings.Contains(out, "already done") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if f.nReads != 0 {
		t.Fatalf("a locked store must not be asked to unlock (reads=%d)", f.nReads)
	}
}

func TestTokenStepAccountWithoutTokenInStoreIsNotDone(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	if err := f.store().Remove(tokAcctID, "t"); err != nil {
		t.Fatal(err)
	}
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "claude-box" || strings.Contains(out, "already done") || strings.Contains(out, "Replace") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	f.wantToken(tokTest)
}

// A claude-box that init did not make is someone's own account: it stays as it
// is and the token goes to default.
func TestTokenStepForeignAccountUntouched(t *testing.T) {
	for name, a := range map[string]account.Account{
		"inherit":      {Name: "claude-box", Provider: account.ProviderClaude, InheritPersonal: true},
		"other secret": {Name: "claude-box", Provider: account.ProviderClaude, TokenSecret: "SOME_OTHER_TOKEN"},
		"no secret":    {Name: "claude-box", Provider: account.ProviderClaude},
		"codex":        {Name: "claude-box", Provider: account.ProviderCodex, TokenSecret: tokAcctID},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokFix(t, false, tokTest)
			f.createAccount(a)
			before, _ := os.ReadFile(f.accountsPath())
			got, ok, out := f.run("y\nn\n", config.Config{})
			if !ok || got != "" || strings.Contains(out, "skipped:") {
				t.Fatalf("got %q,%v: %s", got, ok, out)
			}
			f.wantDefault(tokDefID, tokTest)
			after, _ := os.ReadFile(f.accountsPath())
			if !bytes.Equal(before, after) {
				t.Fatalf("accounts.json changed:\n%s\n%s", before, after)
			}
		})
	}
}

func TestTokenStepFreshLinuxAsksPassphrase(t *testing.T) {
	f := newTokFix(t, true, "short", tokPass, tokPass, tokTest)
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if !strings.Contains(out, "at least 12") {
		t.Fatalf("a short passphrase must be refused with the reason: %s", out)
	}
	for _, secret := range []string{tokPass, "short"} {
		if strings.Contains(out, secret) {
			t.Fatalf("the passphrase %q was echoed: %s", secret, out)
		}
	}
	st := f.store()
	if !st.Status().Initialized {
		t.Fatal("store not initialized")
	}
	if st.Status().Locked {
		t.Fatal("the new store must be left unlocked, like culibox store init")
	}
	if err := st.Lock("t"); err != nil {
		t.Fatal(err)
	}
	if err := st.Unlock([]byte(tokPass), time.Minute, "t"); err != nil {
		t.Fatalf("the passphrase typed must unlock the store: %v", err)
	}
	f.wantDefault(tokDefID, tokTest)
	f.wantNoAccountsFile()
}

func TestTokenStepLinuxPassphraseMismatchReasks(t *testing.T) {
	f := newTokFix(t, true, tokPass, "a different passphrase", tokPass, tokPass, tokTest)
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "" || !strings.Contains(out, "do not match") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if err := f.store().Unlock([]byte(tokPass), time.Minute, "t"); err != nil {
		t.Fatal(err)
	}
	f.wantDefault(tokDefID, tokTest)
}

func TestTokenStepLinuxPassphraseGivesUp(t *testing.T) {
	f := newTokFix(t, true, "a", "b", "c")
	name, ok, out := f.run("y\nn\n", config.Config{})
	if ok || name != "" || !strings.Contains(out, "stopped:") || !strings.Contains(out, "culibox store init") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if f.store().Status().Initialized {
		t.Fatal("no store without a passphrase")
	}
}

func TestTokenStepLockedStoreStillSets(t *testing.T) {
	f := newTokFix(t, true, tokTest)
	if err := f.store().Init([]byte(tokPass), "t"); err != nil {
		t.Fatal(err)
	}
	if !f.store().Status().Locked {
		t.Fatal("setup: store should be locked")
	}
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if f.nReads != 1 {
		t.Fatalf("only the token may be read, got %d reads", f.nReads)
	}
	if err := f.store().Unlock([]byte(tokPass), time.Minute, "t"); err != nil {
		t.Fatal(err)
	}
	f.wantDefault(tokDefID, tokTest)
}

// Mac run 2026-11-30: with the store already made, an empty paste asked again and Ctrl-C was the way out. An empty (or
// whitespace-only) paste now skips the step at once with the sentence that names where a token is added later, and the prompt
// says Enter skips.
func TestTokenStepEmptyTokenSkipsAtOnce(t *testing.T) {
	for _, linux := range []bool{false, true} {
		for _, paste := range []string{"", "  \n", "\r\n"} {
			f := newTokFix(t, linux, paste, tokTest)
			if linux {
				f.reads = append([]string{tokPass, tokPass}, f.reads...)
			}
			name, ok, out := f.run("y\nn\n", config.Config{})
			if !ok || name != "" {
				t.Fatalf("linux=%v paste=%q got %q,%v: %s", linux, paste, name, ok, out)
			}
			wantReads := 1
			if linux {
				wantReads = 3 // the two passphrase reads, then the one empty paste
			}
			if f.nReads != wantReads {
				t.Fatalf("linux=%v paste=%q: an empty paste is not asked again: reads=%d out=%s", linux, paste, f.nReads, out)
			}
			if !strings.Contains(out, "  skipped: "+initTokenSkipped+"\n") || strings.Contains(out, "nothing was pasted") {
				t.Fatalf("linux=%v paste=%q: %s", linux, paste, out)
			}
			if !strings.Contains(out, "Paste the token (input hidden, Enter to skip): ") {
				t.Fatalf("the prompt must say Enter skips: %s", out)
			}
			if _, found := f.account(); found {
				t.Fatal("no account without a token")
			}
			if l, _ := f.store().List(); len(l) != 0 {
				t.Fatalf("stored %v", l)
			}
		}
	}
}

// The reported case: the store was made earlier (by init or the web UI) and holds no claude-box token.
func TestTokenStepEmptyTokenOnAnExistingStoreSkips(t *testing.T) {
	for _, linux := range []bool{false, true} {
		f := newTokFix(t, linux, "", tokTest)
		var pass []byte
		if linux {
			pass = []byte(tokPass)
		}
		if err := f.store().Init(pass, "t"); err != nil {
			t.Fatal(err)
		}
		name, ok, out := f.run("y\nn\n", config.Config{})
		if !ok || name != "" || f.nReads != 1 || !strings.Contains(out, "  skipped: "+initTokenSkipped+"\n") {
			t.Fatalf("linux=%v got %q,%v reads=%d: %s", linux, name, ok, f.nReads, out)
		}
		if l, err := f.store().List(); err != nil || len(l) != 0 {
			t.Fatalf("linux=%v: no token may be stored: %v %v", linux, l, err)
		}
	}
}

func TestTokenStepReadErrorIsSkipped(t *testing.T) {
	f := newTokFix(t, false)
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "" || !strings.Contains(out, "skipped:") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
}

func TestTokenStepWhitespaceTrimmedAndInnerWhitespaceReasks(t *testing.T) {
	f := newTokFix(t, false, tokTest+" extra", "  "+tokTest+"\r\n")
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "" || f.nReads != 2 {
		t.Fatalf("got %q,%v reads=%d: %s", name, ok, f.nReads, out)
	}
	if !strings.Contains(out, "spaces") {
		t.Fatalf("the reason must be said: %s", out)
	}
	f.wantDefault(tokDefID, tokTest)
}

func TestTokenStepOddPrefixConfirms(t *testing.T) {
	const odd = "TESTTOKEN-no-prefix"
	f := newTokFix(t, false, odd)
	name, ok, out := f.run("y\nn\ny\n", config.Config{})
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if !strings.Contains(out, "doesn't look like a Claude token; use it anyway? [y/N]") {
		t.Fatalf("out=%s", out)
	}
	f.wantDefault(tokDefID, odd)
}

func TestTokenStepOddPrefixDeclinedReasksOnceThenSkips(t *testing.T) {
	f := newTokFix(t, false, "nope", "still-nope")
	name, ok, out := f.run("y\nn\nn\nn\n", config.Config{})
	if !ok || name != "" || !strings.Contains(out, "skipped:") || f.nReads != 2 {
		t.Fatalf("got %q,%v reads=%d: %s", name, ok, f.nReads, out)
	}
	if l, _ := f.store().List(); len(l) != 0 {
		t.Fatalf("stored %v", l)
	}
}

func TestTokenStepOddPrefixEnterIsNo(t *testing.T) {
	f := newTokFix(t, false, "nope", tokTest)
	name, ok, out := f.run("y\nn\n\n", config.Config{})
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	f.wantDefault(tokDefID, tokTest)
}

func TestTokenStepKeychainUnavailableStops(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.k.FailSave(&secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "keychain locked"})
	name, ok, out := f.run("y\nn\n", config.Config{})
	if ok || name != "" || !strings.Contains(out, "stopped:") || !strings.Contains(out, "Unlock the login keychain") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if _, found := f.account(); found {
		t.Fatal("no account when the store is not usable")
	}
}

func TestTokenStepKeychainUnavailableOnExistingStoreStopsBeforeAnyPrompt(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	if err := f.store().Init(nil, "t"); err != nil {
		t.Fatal(err)
	}
	f.k.FailLoad(&secretstore.UnavailableError{Kind: secretstore.KindKeyLost, Reason: "no key", StoreDir: filepath.Join(f.dataDir, "store")})
	name, ok, out := f.run("n\n", config.Config{})
	if ok || name != "" || !strings.Contains(out, "stopped:") || f.nReads != 0 || len(f.runs) != 0 {
		t.Fatalf("got %q,%v reads=%d: %s", name, ok, f.nReads, out)
	}
}

func TestTokenStepSetFailureNeverShowsTheToken(t *testing.T) {
	huge := "sk-ant-" + strings.Repeat("A", secretstore.MaxValueBytes+1)
	f := newTokFix(t, false, huge)
	name, ok, out := f.run("y\nn\n", config.Config{})
	if ok || name != "" || !strings.Contains(out, "stopped:") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if strings.Contains(out, "AAAAAAAA") {
		t.Fatalf("token material in output: %.200s", out)
	}
	if _, found := f.account(); found {
		t.Fatal("the account must not exist when the token was not stored")
	}
}

func TestTokenStepWipesTheTokenBuffer(t *testing.T) {
	f := newTokFix(t, false)
	var held []byte
	d := f.deps()
	d.readSecret = func() ([]byte, error) {
		held = []byte("  " + tokTest + "\n")
		return held, nil
	}
	var b bytes.Buffer
	if _, _, ok := initTokenStep(newTestUI("y\nn\n", &b), config.Config{}, f.dataDir, d); !ok {
		t.Fatal(b.String())
	}
	if strings.Contains(string(held), "TESTTOKEN") {
		t.Fatalf("token bytes survive in the read buffer: %q", held)
	}
}

// addOtherAccount writes another account to accounts.json through its own
// store, as a Settings save or a second process would.
func (f *tokFix) addOtherAccount(name string) {
	f.t.Helper()
	f.createAccount(account.Account{Name: name, Provider: account.ProviderClaude, InheritPersonal: true})
}

func (f *tokFix) hasAccount(name string) bool {
	f.t.Helper()
	as, err := account.Open(f.accountsPath(), f.dataDir, filepath.Join(f.dataDir, "..", "claude-default"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer as.Close()
	_, err = as.Resolve(name)
	return err == nil
}

func TestTokenStepKeepsAnAccountAddedWhileItWaited(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	d := f.deps()
	d.run = func(name string, args ...string) error { // the browser login takes minutes
		f.addOtherAccount("work")
		return nil
	}
	var b bytes.Buffer
	name, _, ok := initTokenStep(newTestUI("y\n\n", &b), config.Config{}, f.dataDir, d)
	noToken(t, b.String())
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, b.String())
	}
	if !f.hasAccount("work") {
		t.Fatalf("the account added meanwhile was dropped:\n%s", b.String())
	}
	f.wantDefault(tokDefID, tokTest)
	if !strings.Contains(b.String(), "restart it") {
		t.Fatalf("a new pointer must tell the user to restart a running serve: %s", b.String())
	}
}

// The user was told Host keeps their own login, so a claude-box that appears
// while the step waits does not take the token, and nothing is linked.
func TestTokenStepBoxAccountAppearingWhileItWaitedIsLeftAlone(t *testing.T) {
	for name, a := range map[string]account.Account{
		"foreign":     {Name: "claude-box", Provider: account.ProviderClaude, InheritPersonal: true},
		"init shaped": {Name: "claude-box", Provider: account.ProviderClaude, TokenSecret: tokAcctID},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokFix(t, false, tokTest)
			d := f.deps()
			d.run = func(string, ...string) error {
				f.createAccount(a)
				return nil
			}
			var b bytes.Buffer
			got, _, ok := initTokenStep(newTestUI("y\n\n", &b), config.Config{}, f.dataDir, d)
			noToken(t, b.String())
			if !ok || got != "" {
				t.Fatalf("got %q,%v: %s", got, ok, b.String())
			}
			f.wantDefault(tokDefID, tokTest)
			if now, _ := f.account(); now != a {
				t.Fatalf("the account was modified: %+v", now)
			}
		})
	}
}

// Combined in Settings while the step waits: the token goes where default
// points now, and nothing is linked.
func TestTokenStepCombinedWhileItWaited(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	d := f.deps()
	d.run = func(string, ...string) error {
		f.combine(tokAcctID)
		return nil
	}
	var b bytes.Buffer
	name, _, ok := initTokenStep(newTestUI("y\n\n", &b), config.Config{}, f.dataDir, d)
	noToken(t, b.String())
	if !ok || name != "" {
		t.Fatalf("got %q,%v: %s", name, ok, b.String())
	}
	f.wantDefault(tokAcctID, tokTest)
	if !account.ReadPersonal(f.dataDir).Combined {
		t.Fatal("the Combine record was lost")
	}
}

func TestTokenStepNoRestartLineWhenNothingWasCreated(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	_, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || strings.Contains(out, "restart") {
		t.Fatalf("out=%s", out)
	}
}

func TestTokenStepNeverWritesConfig(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.run("y\nn\n", config.Config{})
	var found []string
	filepath.WalkDir(filepath.Dir(f.dataDir), func(p string, _ os.DirEntry, _ error) error {
		if filepath.Base(p) == "config.json" {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("step 6 must not write config.json: %v", found)
	}
}

func TestTokenStepNoMakesNothing(t *testing.T) {
	for _, linux := range []bool{false, true} {
		f := newTokFix(t, linux, tokTest)
		name, ok, out := f.run("n\n", config.Config{})
		if !ok || name != "" || !strings.Contains(out, "  skipped: "+initTokenSkipped+"\n") {
			t.Fatalf("linux=%v got %q,%v: %s", linux, name, ok, out)
		}
		if f.nReads != 0 || len(f.runs) != 0 || f.store().Status().Initialized {
			t.Fatalf("linux=%v: a no reads nothing, runs nothing, makes no store", linux)
		}
		for _, p := range []string{filepath.Join(f.dataDir, "store"), f.accountsPath(), filepath.Join(f.dataDir, account.PersonalFile)} {
			if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("linux=%v: %s exists", linux, p)
			}
		}
	}
}

// A no on an existing store that holds no claude-box token changes nothing:
// no read, no run, no token, no account.
func TestTokenStepNoOnAnExistingStoreWithoutTheTokenMakesNothing(t *testing.T) {
	for _, linux := range []bool{false, true} {
		f := newTokFix(t, linux, tokTest)
		var pass []byte
		if linux {
			pass = []byte(tokPass)
		}
		if err := f.store().Init(pass, "t"); err != nil {
			t.Fatal(err)
		}
		name, ok, out := f.run("n\n", config.Config{})
		if !ok || name != "" || !strings.Contains(out, "  skipped: "+initTokenSkipped+"\n") {
			t.Fatalf("linux=%v got %q,%v: %s", linux, name, ok, out)
		}
		if f.nReads != 0 || len(f.runs) != 0 {
			t.Fatalf("linux=%v: a no reads nothing and runs nothing (reads=%d runs=%v)", linux, f.nReads, f.runs)
		}
		if l, err := f.store().List(); err != nil || len(l) != 0 {
			t.Fatalf("linux=%v: no token may be stored: %v %v", linux, l, err)
		}
		if _, err := os.Stat(f.accountsPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("linux=%v: no accounts file", linux)
		}
	}
}

func TestTokenStepSaysWhyBeforeThePassphrase(t *testing.T) {
	f := newTokFix(t, true, tokPass, tokPass, tokTest)
	_, ok, out := f.run("y\nn\n", config.Config{Store: config.StoreConfig{UnlockTTL: "12h"}})
	if !ok {
		t.Fatal(out)
	}
	order := []string{initTokenWhy, initTokenWhyDefault, initTokenAsk + " [Y/n]",
		initPassphraseWhy(12*time.Hour, false)[0], "after 12 hours, you type it again", "Until then, boxes that use the token do not start.", initPassphraseWhy(time.Hour, false)[2],
		"Passphrase (input hidden)", initSetupTokenWhat, initSetupTokenAsk + " [Y/n]", "Paste the token"}
	at := -1
	for _, w := range order {
		i := strings.Index(out, w)
		if i <= at {
			t.Fatalf("%q missing or out of order:\n%s", w, out)
		}
		at = i
	}
	if strings.Contains(out, initStoreKeychain) {
		t.Fatal("no Keychain line on Linux")
	}
	if strings.Contains(out, "on a box or on Host") {
		t.Fatalf("default's token does not stop Host sessions: %s", out)
	}
	if !strings.Contains(out, fmt.Sprintf("at least %d characters", secretstore.MinPassphraseChars)) {
		t.Fatalf("the minimum length is said: %s", out)
	}
}

// claude-box's token is what its Host sessions sign in with, so a locked store
// stops those too. An install with the account but no store yet sees this.
func TestTokenStepBoxAccountPassphraseTextNamesHost(t *testing.T) {
	f := newTokFix(t, true, tokPass, tokPass, tokTest)
	f.createAccount(account.Account{Name: "claude-box", Provider: account.ProviderClaude, TokenSecret: tokAcctID})
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "claude-box" {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	if !strings.Contains(out, "Until then, claude sessions that use the token do not start, on a box or on Host.") ||
		strings.Contains(out, "boxes that use the token") {
		t.Fatalf("out=%s", out)
	}
}

// The file breaks while the step waits: nothing is stored, and it says so.
func TestTokenStepAccountsUnreadableAfterThePaste(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	d := f.deps()
	d.run = func(string, ...string) error {
		return os.WriteFile(f.accountsPath(), []byte("{"), 0o600)
	}
	var b bytes.Buffer
	name, _, ok := initTokenStep(newTestUI("y\n\n", &b), config.Config{}, f.dataDir, d)
	noToken(t, b.String())
	if ok || name != "" || !strings.Contains(b.String(), "stopped: the token was not stored: the accounts file cannot be read (") {
		t.Fatalf("got %q,%v: %s", name, ok, b.String())
	}
	if l, err := f.store().List(); err != nil || len(l) != 0 {
		t.Fatalf("stored %v %v", l, err)
	}
}

func TestInitTTLText(t *testing.T) {
	for d, want := range map[time.Duration]string{168 * time.Hour: "7 days", 24 * time.Hour: "1 day", 12 * time.Hour: "12 hours", time.Hour: "1 hour", 90 * time.Minute: "1h30m0s"} {
		if got := initTTLText(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

func TestTokenStepKeyringFailureThenRerunSavesTheToken(t *testing.T) {
	f := newTokFix(t, true, tokPass, tokPass, tokTest)
	f.k.FailSave(errors.New("keyctl: operation not permitted"))
	name, ok, out := f.run("y\n", config.Config{})
	if ok || name != "" || !strings.Contains(out, "the store was created but cannot be unlocked here (") ||
		!strings.Contains(out, "Run culibox init again: it can still save the token.") ||
		!strings.Contains(out, "a container with default seccomp blocks (see docs/STORE.md)") ||
		strings.Contains(out, "run culibox store unlock, then culibox init again") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	// The re-run the text names: the store is there and locked; Set works on it.
	name, ok, out = f.run("y\nn\n", config.Config{})
	if !ok || name != "" || f.nReads != 3 {
		t.Fatalf("rerun got %q,%v reads=%d: %s", name, ok, f.nReads, out)
	}
	f.k.FailSave(nil)
	if err := f.store().Unlock([]byte(tokPass), time.Minute, "t"); err != nil {
		t.Fatal(err)
	}
	f.wantDefault(tokDefID, tokTest)
	f.wantNoAccountsFile()
}

// Combine is refused while CLAUDE_CONFIG_DIR is an account's own folder. The
// claude-box init made is there all the same, so its token is the one replaced.
func TestTokenStepConfigDirInsideTheAccountsFolder(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(f.dataDir, "accounts", "claude-box", "claude"))
	name, ok, out := f.run("y\nn\n", config.Config{})
	if !ok || name != "claude-box" || !strings.Contains(out, "Replace the token?") {
		t.Fatalf("got %q,%v: %s", name, ok, out)
	}
	f.wantToken(tokTest)
	f.wantLinked()
	if got := account.ReadPersonal(f.dataDir).TokenSecret; got != "" {
		t.Fatalf("default points at %q", got)
	}
}

// A skip names the button of the row the token would go to, in the page's own
// words (internal/web/static/accounts.js).
func TestTokenStepSkipNamesTheRowsButton(t *testing.T) {
	js, err := os.ReadFile(filepath.Join("..", "..", "internal", "web", "static", "accounts.js"))
	if err != nil {
		t.Fatal(err)
	}
	const onDefault, onBox = "Set up a token for boxes", "Paste a setup-token (for boxes)"
	for _, w := range []string{onDefault, onBox} {
		if !strings.Contains(string(js), `"`+w+`"`) {
			t.Errorf("the accounts page has no button %q", w)
		}
	}
	for _, in := range []string{"n\n", "y\nn\n"} { // a no, and an empty paste
		f := newTokFix(t, false, "")
		if _, ok, out := f.run(in, config.Config{}); !ok || !strings.Contains(out, "→ default → "+onDefault+".") || strings.Contains(out, onBox) {
			t.Errorf("default, %q: %s", in, out)
		}
		f = newTokFix(t, false, "")
		f.seed("")
		if err := f.store().Remove(tokAcctID, "t"); err != nil {
			t.Fatal(err)
		}
		if _, ok, out := f.run(in, config.Config{}); !ok || !strings.Contains(out, "→ claude-box → "+onBox+".") || strings.Contains(out, onDefault) {
			t.Errorf("claude-box, %q: %s", in, out)
		}
	}
}
