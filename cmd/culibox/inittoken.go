package main

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/storerefs"
	"github.com/culiops/culibox/internal/web"
)

// initAccountName is the account an earlier init made for the box Claude token.
// A new install has none: the token is the default account's.
const initAccountName = account.BoxAccount

// The words of the token step: why a secret is asked for, what is skipped on a
// no, and what `claude setup-token` does. initTokenWhyHost is for an install
// with claude-box, initTokenWhyDefault for every other.
const (
	initTokenWhy        = "Boxes never get your personal Claude login. They need their own token, from `claude setup-token`."
	initTokenWhyHost    = "After init, `claude` sessions on Host use this token too, not your personal login."
	initTokenWhyDefault = "Sign in with the Claude account you use in your terminal. Sessions on Host keep your own login; they use this token only when that login has ended."
	// A skip ends with the row the token would go to and that row's button.
	initTokenSkippedLead = "no token. A boxed claude asks you to log in inside each box. Add one later: run culibox init again, or Settings → Agent accounts → "
	initTokenAsk         = "Set up a Claude token for boxes now?"
	initTokenSkipped     = initTokenSkippedLead + "default → Set up a token for boxes."
	initTokenSkippedBox  = initTokenSkippedLead + initAccountName + " → Paste a setup-token (for boxes)."
	initStoreKeychain    = "The store's key is kept in your macOS Keychain: no passphrase."
	initSetupTokenWhat   = "`claude setup-token` opens a browser to sign in to your Claude account, then prints a token. No browser here (for example over SSH)? Answer n, run it on a machine with a browser, and paste the token."
	initSetupTokenAsk    = "Run `claude setup-token` now?"
)

// initPassphraseWhy are the Linux lines said before the passphrase is asked.
// box says the token is claude-box's, whose Host sessions use it too; default's
// Host sessions keep their own login.
func initPassphraseWhy(ttl time.Duration, box bool) []string {
	stops := "boxes that use the token do not start."
	if box {
		stops = "claude sessions that use the token do not start, on a box or on Host."
	}
	return []string{
		fmt.Sprintf("CuliBox keeps the token in an encrypted store on this machine. Choose a passphrase for it (at least %d characters).", secretstore.MinPassphraseChars),
		"After a reboot, or after " + initTTLText(ttl) + ", you type it again (`culibox store unlock`, or Unlock in the web page). Until then, " + stops,
		"Agents in boxes cannot read the store.",
	}
}

// initTTLText says a duration in whole days or whole hours when it is one,
// else as Go prints it.
func initTTLText(d time.Duration) string {
	plural := func(n time.Duration, unit string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s", unit)
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	switch {
	case d > 0 && d%(24*time.Hour) == 0:
		return plural(d/(24*time.Hour), "day")
	case d > 0 && d%time.Hour == 0:
		return plural(d/time.Hour, "hour")
	}
	return d.String()
}

// initTokenWanted says why the step asks for a secret, then asks first. box
// says the token is claude-box's, which changes what Host sessions do with it.
// A no is a skip: nothing is created, read or run.
func initTokenWanted(u *initUI, box bool) bool {
	u.say("%s", initTokenWhy)
	if box {
		u.say("%s", initTokenWhyHost)
	} else {
		u.say("%s", initTokenWhyDefault)
	}
	if u.ask(initTokenAsk, true) {
		return true
	}
	u.skipped(initTokenSkippedFor(box))
	return false
}

func initTokenSkippedFor(box bool) string {
	if box {
		return initTokenSkippedBox
	}
	return initTokenSkipped
}

// How many times a token, or a new passphrase, is asked for before the step
// gives up.
const (
	initTokenAttempts      = 2
	initPassphraseAttempts = 3
)

// initTokenStep is step 6: the box's Claude token, kept in the encrypted store
// and used by the default account. An install that still has the claude-box
// account an earlier init made keeps the token there, so there are never two.
// It returns that account's name when it is ready to link ("claude-box"), ""
// when there is nothing to link (saved on default, or skipped), and ok=false
// when it stopped. storedNow is true only when this run stored the token; a
// token kept from an earlier run ("Replace the token?" answered no) is false,
// so the link after this step asks first.
//
// The token is read with no echo, never printed, logged, put in a message or
// written to config.json, and its bytes are wiped once the store has it. Every
// message below is built from fixed text, ids, paths and store errors (which
// carry no value).
func initTokenStep(u *initUI, cfg config.Config, dataDir string, d initDeps) (acct string, storedNow, ok bool) {
	u.begin("Claude token")

	// The accounts are read now to decide, and read again right before the
	// writes: the login and the paste in between take minutes, and Settings may
	// have combined claude-box into default meanwhile.
	accts, err := initOpenAccounts(dataDir)
	if err != nil {
		u.stopped(fmt.Sprintf("the accounts file cannot be read (%v); fix that, then run culibox init again", err))
		return "", false, false
	}
	box := accts.HasInitMade()
	tokenID := accts.DefaultTokenID()
	// claude-box is there, or default already points at a token.
	inUse := box || accts.Personal().TokenSecret != ""
	if box {
		tokenID = account.TokenID(initAccountName)
	}
	accts.Close()

	audit := &lazyAudit{path: filepath.Join(dataDir, "audit.db")}
	defer audit.Close()
	st := secretstore.Open(dataDir, d.newKeeper(dataDir), audit)

	status := st.Status()
	if status.Initialized {
		if status.Unavailable != nil {
			u.stopped(status.Unavailable.Fix())
			return "", false, false
		}
		// List never decrypts, so a locked store answers without a passphrase.
		stored, err := storeHasID(st, tokenID)
		if err != nil {
			u.stopped(storeErrText(err) + "; fix that, then run culibox init again")
			return "", false, false
		}
		if inUse && stored {
			// Saving on default is the person's word that the token is theirs, so
			// a replace says whose it should be too.
			if !box {
				u.say("%s", initTokenWhyDefault)
			}
			// A yes here is the consent: no second question.
			if !u.ask("Replace the token?", false) {
				if box {
					u.already(fmt.Sprintf("account %s with its token in the store", initAccountName))
					return initAccountName, false, true
				}
				u.already("the default account with its token in the store")
				return "", false, true
			}
		} else if !initTokenWanted(u, box) {
			return "", false, true
		}
	} else {
		// A no leaves no store, no account, nothing on disk.
		if !initTokenWanted(u, box) {
			return "", false, true
		}
		if status.Unavailable != nil {
			u.stopped(status.Unavailable.Fix())
			return "", false, false
		}
	}
	// A token is wanted: before anything is made or asked for, the value it
	// goes to must be its own.
	if !initTokenUnshared(u, cfg, dataDir, tokenID, box) {
		return "", false, false
	}
	if !status.Initialized && !initStoreInit(u, st, cfg, box, d) {
		return "", false, false
	}

	token := initReadToken(u, cfg, d)
	if token == nil {
		u.skipped(initTokenSkippedFor(box))
		return "", false, true
	}
	accts, err = initOpenAccounts(dataDir)
	if err != nil {
		wipe(token)
		u.stopped(fmt.Sprintf("the token was not stored: the accounts file cannot be read (%v); fix that, then run culibox init again", err))
		return "", false, false
	}
	defer accts.Close()
	// claude-box takes the token only when it did at the start too: one that
	// appeared meanwhile would contradict what was said about Host sessions.
	box = box && accts.HasInitMade()
	if !box {
		tokenID = accts.DefaultTokenID()
	}
	// Asked again: an entry may have been made while the token was fetched.
	if !initTokenUnshared(u, cfg, dataDir, tokenID, box) {
		wipe(token)
		return "", false, false
	}
	err = st.Set(tokenID, token, storeActor)
	wipe(token)
	if err != nil {
		initStoreFailed(u, err)
		return "", false, false
	}
	if box {
		u.say("the token is in the encrypted store as %s; account %s uses it", tokenID, initAccountName)
		u.done()
		return initAccountName, true, true
	}
	// The token is in the store first, so default never points at nothing.
	changed := accts.Personal().TokenSecret != tokenID
	if _, err := accts.SetDefaultToken(tokenID); err != nil {
		u.stopped(fmt.Sprintf("the token is stored as %s but the default account could not be set to use it (%v); run culibox init again", tokenID, err))
		return "", false, false
	}
	u.say("the token is in the encrypted store as %s; the default account uses it", tokenID)
	initSayNamedAccounts(u, cfg, accts.Personal())
	if changed {
		// A running serve read the pointer when it started.
		u.say("if culibox serve is already running, restart it so it picks up the token")
	}
	u.done()
	return "", true, true
}

// initTokenUnshared checks that nothing else reads the store value id, where the
// Claude token is about to go: saving it would replace that entry's value, and
// the entry would then send the token where it sends its own. box says the id
// is claude-box's, else default's; that account's own claim is expected. It
// changes nothing; false means the step is stopped.
func initTokenUnshared(u *initUI, cfg config.Config, dataDir, id string, box bool) bool {
	owner := account.Default
	if box {
		owner = initAccountName
	}
	by, err := initStoreClaims(cfg, dataDir, id, "accounts/"+owner+".token_secret")
	switch {
	case err != nil:
		u.stopped(fmt.Sprintf("the token was not stored: cannot tell what else reads the store value %s (%v)\nfix that, then run culibox init again", id, err))
	case len(by) > 0:
		u.stopped(fmt.Sprintf("the token was not stored: %s already reads the store value %s, so it would get your Claude token\ngive that entry another store id, or remove it, then run culibox init again", strings.Join(by, ", "), id))
	default:
		return true
	}
	return false
}

// initStoreClaims lists who but self reads the store value id, ignoring case,
// from the definitions the web screen checks a save against: config.json,
// credentials.json, profiles.json and the accounts. A file that cannot be read
// is an error, since it may hold such a definition.
func initStoreClaims(cfg config.Config, dataDir, id, self string) ([]string, error) {
	creds, _, err := credfile.Load(dataDir)
	if err == nil {
		err = creds.CanSave()
	}
	if err != nil {
		return nil, fmt.Errorf("credentials.json: %w", err)
	}
	profilesPath := cfg.ResolvedProfilesPath(dataDir)
	profiles, parseErr, err := store.OpenOrReadOnly(profilesPath)
	if err == nil {
		err = parseErr
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", profilesPath, err)
	}
	cfg.AWSConnections = nil // they read no store value, and the merge logs their acks
	merged, src, _ := credfile.Merge(cfg, creds)
	// An entry the merge left out still counts, as on the web screen.
	for _, a := range creds.GitHubApps {
		if src[credfile.KindGitHubApp+"/"+a.Name] != credfile.SourceWeb {
			merged.GitHubApps = append(slices.Clip(merged.GitHubApps), a)
		}
	}
	for _, t := range creds.StaticTokens {
		if src[credfile.KindToken+"/"+t.Name] != credfile.SourceWeb {
			merged.StaticTokens = append(slices.Clip(merged.StaticTokens), t)
		}
	}
	merged.Agents = web.MergeProfiles(cfg.Agents, profiles.List(), cfg.Options)
	return storerefs.ClaimedBy(storerefs.Claims(merged, storerefs.ReadAccounts(dataDir)), id, self), nil
}

// initSayNamedAccounts names each claude agent in config.json that signs in with
// an account other than default, so the token just saved is not the one it uses.
func initSayNamedAccounts(u *initUI, cfg config.Config, p account.Personal) {
	for _, a := range cfg.Agents {
		if (a.Name == "claude" || filepath.Base(a.Bin) == "claude") && p.Canonical(a.Account) != account.Default {
			u.say("agent %s signs in with account %s, not with the token just saved", a.Name, a.Account)
		}
	}
}

// storeHasID says whether the store lists id. List never decrypts, so a
// locked store answers without a passphrase.
func storeHasID(st *secretstore.Store, id string) (bool, error) {
	ents, err := st.List()
	if err != nil {
		return false, err
	}
	for _, e := range ents {
		if e.ID == id {
			return true, nil
		}
	}
	return false, nil
}

// initOpenAccounts loads the account store fresh. The caller closes it.
func initOpenAccounts(dataDir string) (*account.Store, error) {
	return account.Open(filepath.Join(dataDir, "accounts.json"), dataDir, bundle.DefaultSource())
}

// initStoreFailed ends the step on a store error: a Keychain problem says its
// fix, anything else its message.
func initStoreFailed(u *initUI, err error) {
	var ue *secretstore.UnavailableError
	if errors.As(err, &ue) {
		u.stopped(ue.Fix())
		return
	}
	u.stopped(storeErrText(err) + "; fix that, then run culibox init again")
}

// initKeyringStop is the stop line when a new Linux store cannot be unlocked
// here. The store exists and is locked, and the token step can save into a
// locked store, so running init again is the order that works.
func initKeyringStop(err error) string {
	return "the store was created but cannot be unlocked here (" + storeErrText(err) + "). Run culibox init again: it can still save the token. " +
		"Sessions that use it need a working kernel keyring, which a container with default seccomp blocks (see docs/STORE.md)."
}

// initStoreInit creates the store: on macOS the master key goes to the Keychain
// with no passphrase; on Linux it asks for a new one (hidden, twice, at least
// secretstore.MinPassphraseChars) and unlocks the new store with it, like
// `culibox store init`.
func initStoreInit(u *initUI, st *secretstore.Store, cfg config.Config, box bool, d initDeps) bool {
	var pass []byte
	if st.Status().PassphraseMode {
		for _, l := range initPassphraseWhy(cfg.StoreUnlockTTL(), box) {
			u.say("%s", l)
		}
		if pass = initNewPassphrase(u, d); pass == nil {
			u.stopped("no passphrase was set; run culibox store init, then culibox init again")
			return false
		}
		defer wipe(pass)
	}
	if pass == nil {
		u.say("%s", initStoreKeychain)
	}
	if err := st.Init(pass, storeActor); err != nil {
		initStoreFailed(u, err)
		return false
	}
	if pass != nil {
		// Init leaves the store locked on purpose; unlock it with the passphrase
		// just typed, so there is no second prompt.
		if err := st.Unlock(pass, cfg.StoreUnlockTTL(), storeActor); err != nil {
			u.stopped(initKeyringStop(err))
			return false
		}
	}
	u.say("created the encrypted store")
	return true
}

// initNewPassphrase reads a new passphrase with no echo and its confirmation,
// asking again when it is short or the two differ. nil = none was given.
func initNewPassphrase(u *initUI, d initDeps) []byte {
	read := func(label string) []byte {
		fmt.Fprintf(u.out, "  %s (input hidden): ", label)
		b, err := d.readSecret()
		fmt.Fprintln(u.out)
		if err != nil {
			return nil
		}
		return b
	}
	for range initPassphraseAttempts {
		first := read("Passphrase")
		if first == nil {
			return nil
		}
		if utf8.RuneCount(first) < secretstore.MinPassphraseChars {
			wipe(first)
			u.say("the passphrase must be at least %d characters", secretstore.MinPassphraseChars)
			continue
		}
		again := read("Repeat the passphrase")
		if again == nil {
			wipe(first)
			return nil
		}
		same := bytes.Equal(first, again)
		wipe(again)
		if same {
			return first
		}
		wipe(first)
		u.say("the two passphrases do not match")
	}
	return nil
}

// initReadToken offers `claude setup-token`, then reads the pasted token. nil
// means none was given. The caller wipes the result.
func initReadToken(u *initUI, cfg config.Config, d initDeps) []byte {
	u.say("%s", initSetupTokenWhat)
	if u.ask(initSetupTokenAsk, true) {
		bin := initClaudeBin(cfg)
		if err := d.run(bin, "setup-token"); err != nil {
			u.say("`claude setup-token` did not finish (%v); you can still paste a token you made another way", err)
		}
	}
	for range initTokenAttempts {
		fmt.Fprint(u.out, "  Paste the token (input hidden, Enter to skip): ")
		raw, err := d.readSecret()
		fmt.Fprintln(u.out)
		if err != nil {
			wipe(raw)
			return nil
		}
		tok := bytes.TrimSpace(raw) // a subslice of raw: wiping raw wipes it
		switch {
		case len(tok) == 0:
			// Enter alone is "skip", not "ask again": the prompt says so, and the caller names where a token is added later.
			wipe(raw)
			return nil
		case bytes.IndexFunc(tok, unicode.IsSpace) >= 0:
			u.say("a token has no spaces or line breaks in it; paste only the token")
		case !bytes.HasPrefix(tok, []byte("sk-ant-")) && !u.ask("doesn't look like a Claude token; use it anyway?", false):
			// declined: ask for another
		default:
			out := bytes.Clone(tok)
			wipe(raw)
			return out
		}
		wipe(raw)
	}
	return nil
}
