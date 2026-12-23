package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/store"
)

// staticTokenReading is a static token entry that reads the store value id.
func staticTokenReading(id string) config.StaticToken {
	return config.StaticToken{Name: "uses-it", Env: []string{"OTHER_TOKEN"},
		Value: config.KeyRef{Type: "store", ID: id}, Egress: []config.TokenEgress{{Host: "api.example.com"}}}
}

// wantRefused checks that the step stopped naming by, asked for no token, ran
// nothing and saved nothing.
func (f *tokFix) wantRefused(ok bool, out, by string) {
	f.t.Helper()
	if ok || !strings.Contains(out, "stopped") || !strings.Contains(out, by) {
		f.t.Fatalf("ok=%v, want a stop naming %s:\n%s", ok, by, out)
	}
	if f.nReads != 0 || len(f.runs) != 0 || strings.Contains(out, "Paste the token") {
		f.t.Fatalf("asked for the token (%d reads, runs %v):\n%s", f.nReads, f.runs, out)
	}
	if got := account.ReadPersonal(f.dataDir).TokenSecret; got != "" {
		f.t.Fatalf("default points at %q", got)
	}
}

// Init must not put the Claude token under an id something else reads: that
// entry would then send it to its own host.
func TestTokenStepRefusesAClaimedID(t *testing.T) {
	writeCreds := func(t *testing.T, f *tokFix, c credfile.File) {
		t.Helper()
		if err := credfile.Save(f.dataDir, c); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		setup func(t *testing.T, f *tokFix) config.Config
		by    string
	}{
		"static token in config.json": {func(*testing.T, *tokFix) config.Config {
			return config.Config{StaticTokens: []config.StaticToken{staticTokenReading(tokDefID)}}
		}, "static_tokens/uses-it"},
		"other letter case": {func(*testing.T, *tokFix) config.Config {
			return config.Config{StaticTokens: []config.StaticToken{staticTokenReading(strings.ToLower(tokDefID))}}
		}, "static_tokens/uses-it"},
		"github app": {func(*testing.T, *tokFix) config.Config {
			return config.Config{GitHubApps: []config.GitHubApp{{Name: "gh", PrivateKey: config.KeyRef{Type: "store", ID: tokDefID}}}}
		}, "github_apps/gh"},
		"profile secret in config.json": {func(*testing.T, *tokFix) config.Config {
			return config.Config{Agents: []config.AgentConfig{{Name: "p", Bin: "claude", Secrets: []string{tokDefID}}}}
		}, "agents/p.secrets"},
		"static token in credentials.json": {func(t *testing.T, f *tokFix) config.Config {
			writeCreds(t, f, credfile.File{StaticTokens: []config.StaticToken{staticTokenReading(tokDefID)}})
			return config.Config{}
		}, "static_tokens/uses-it"},
		// config.json's entry of the same name wins the merge; the web one is
		// still on disk and counts once that one goes.
		"shadowed entry in credentials.json": {func(t *testing.T, f *tokFix) config.Config {
			writeCreds(t, f, credfile.File{StaticTokens: []config.StaticToken{staticTokenReading(tokDefID)}})
			return config.Config{StaticTokens: []config.StaticToken{staticTokenReading("OTHER_ID")}}
		}, "static_tokens/uses-it"},
		"profile secret in profiles.json": {func(t *testing.T, f *tokFix) config.Config {
			st, err := store.Open(config.Config{}.ResolvedProfilesPath(f.dataDir))
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Save(config.AgentConfig{Name: "saved", Bin: "claude", Secrets: []string{tokDefID}}); err != nil {
				t.Fatal(err)
			}
			return config.Config{}
		}, "agents/saved.secrets"},
		"named account": {func(_ *testing.T, f *tokFix) config.Config {
			f.createAccount(account.Account{Name: "work", Provider: account.ProviderClaude, TokenSecret: tokDefID})
			return config.Config{}
		}, "accounts/work.token_secret"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokFix(t, false, tokTest)
			cfg := c.setup(t, f)
			_, ok, out := f.run("y\ny\n", cfg)
			f.wantRefused(ok, out, c.by)
			if f.store().Status().Initialized {
				t.Fatal("a store was created")
			}
		})
	}
}

// The value the other entry reads stays as it was.
func TestTokenStepClaimedIDKeepsTheValue(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	st := f.store()
	if err := st.Init(nil, "t"); err != nil {
		t.Fatal(err)
	}
	if err := st.Set(tokDefID, []byte("theirs-marker"), "t"); err != nil {
		t.Fatal(err)
	}
	_, ok, out := f.run("y\ny\n", config.Config{StaticTokens: []config.StaticToken{staticTokenReading(tokDefID)}})
	f.wantRefused(ok, out, "static_tokens/uses-it")
	if v, err := f.store().Get(tokDefID); err != nil || string(v) != "theirs-marker" {
		t.Fatalf("their value changed: %v", err)
	}
}

// The claude-box account's own claim on its id is not somebody else's; another
// entry's is.
func TestTokenStepClaimedBoxAccountID(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	f.seed("")
	_, ok, out := f.run("y\ny\n", config.Config{StaticTokens: []config.StaticToken{staticTokenReading(tokAcctID)}})
	f.wantRefused(ok, out, "static_tokens/uses-it")
	if strings.Contains(out, "accounts/claude-box") {
		t.Fatalf("claude-box's own claim is named:\n%s", out)
	}
	f.wantToken("sk-ant-oat01-OLDOLD")
}

// A no saves nothing, so there is nothing to refuse.
func TestTokenStepClaimedIDDeclined(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	_, ok, out := f.run("n\n", config.Config{StaticTokens: []config.StaticToken{staticTokenReading(tokDefID)}})
	if !ok || strings.Contains(out, "stopped") {
		t.Fatalf("ok=%v:\n%s", ok, out)
	}
}

// When who reads the id cannot be told, nothing is saved.
func TestTokenStepUnreadableDefinitionsStop(t *testing.T) {
	for name, path := range map[string]func(dataDir string) string{
		"credentials.json": credfile.Path,
		"profiles.json":    config.Config{}.ResolvedProfilesPath,
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokFix(t, false, tokTest)
			if err := os.WriteFile(path(f.dataDir), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, ok, out := f.run("y\ny\n", config.Config{})
			f.wantRefused(ok, out, name)
		})
	}
}

// The login and the paste take minutes: an entry made meanwhile still counts.
func TestTokenStepIDClaimedWhileItWaited(t *testing.T) {
	f := newTokFix(t, false, tokTest)
	d := f.deps()
	read := d.readSecret
	d.readSecret = func() ([]byte, error) {
		if err := credfile.Save(f.dataDir, credfile.File{StaticTokens: []config.StaticToken{staticTokenReading(tokDefID)}}); err != nil {
			t.Fatal(err)
		}
		return read()
	}
	var out strings.Builder
	_, stored, ok := initTokenStep(newTestUI("y\nn\n", &out), config.Config{}, f.dataDir, d)
	noToken(t, out.String())
	if ok || stored || !strings.Contains(out.String(), "static_tokens/uses-it") {
		t.Fatalf("ok=%v stored=%v:\n%s", ok, stored, out.String())
	}
	if _, err := f.store().Get(tokDefID); !errors.Is(err, secretstore.ErrNoSuchValue) {
		t.Fatalf("the token was stored: %v", err)
	}
}
