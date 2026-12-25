package web

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/secretstore"
)

type accountView struct {
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	TokenSecret     string `json:"token_secret,omitempty"`
	InheritPersonal bool   `json:"inherit_personal,omitempty"`
	Default         bool   `json:"default,omitempty"`
	// token | token_locked | token_unavailable | token_missing | logged_in | unknown. A set token wins
	// over a login: the launcher injects it, and Claude Code prefers it.
	LoginState string `json:"login_state"`
	// TokenSavedAt is when the saved token was stored (the store entry's time); left out when the token comes from a
	// secret_sources env or file source, or the account has none (#388).
	TokenSavedAt *time.Time `json:"token_saved_at,omitempty"`
	ConfigDir    string     `json:"config_dir"` // ~-relative for display
	// HostLogin is usable | ended | aside | elsewhere | unknown: whether this machine's
	// own sign-in works. Only on GET, and only for the default account with a token,
	// which stands in on Host when that sign-in has ended or was set aside; not when
	// the person's Claude settings sign in, or send it, elsewhere.
	HostLogin launcher.HostLogin `json:"host_login,omitempty"`
	// HostLoginChecking: a check is still running, so HostLogin is the last answer
	// there was. Asking again soon gives the new one.
	HostLoginChecking bool `json:"host_login_checking,omitempty"`
	// HostLoginSetAside: use-own-login has something to take back. With HostLogin
	// usable it is the sign-in of projects that have another one (another program or
	// folder).
	HostLoginSetAside bool `json:"host_login_set_aside,omitempty"`
	// Combine is offer | separate on the claude-box account that can be combined
	// into default (account.Store.CombineOffer). AKA are the other names that
	// mean this account: claude-box on a combined default.
	Combine string   `json:"combine,omitempty"`
	AKA     []string `json:"aka,omitempty"`
}

// hostLoginWait is how long the accounts list waits for the sign-in check. The
// check goes on by itself, and the page asks again while host_login_checking is
// true (accounts.js, acctLoginWatch).
const hostLoginWait = 300 * time.Millisecond

func (s *Server) accountView(r account.Resolved) accountView {
	v := accountView{Name: r.Name, Provider: r.Provider, TokenSecret: r.TokenSecret,
		InheritPersonal: r.InheritPersonal, Default: r.IsDefault, LoginState: "unknown", ConfigDir: tildePath(s.Home, r.ConfigDir)}
	switch tok := s.tokenState(r.Account); {
	case tok != "":
		v.LoginState = tok
		if s.AccountTokenSaved != nil {
			if at, ok := s.AccountTokenSaved(r.Account); ok {
				v.TokenSavedAt = &at
			}
		}
	case fileExistsWeb(filepath.Join(r.ConfigDir, ".credentials.json")):
		v.LoginState = "logged_in"
	}
	switch {
	case r.IsDefault && s.Accounts.Canonical(account.BoxAccount) == account.Default:
		v.AKA = []string{account.BoxAccount}
	case r.Name == account.BoxAccount && s.Combiner != nil:
		v.Combine = s.Accounts.CombineOffer()
	}
	return v
}

// tokenState is an account's login_state when it has a token_secret ("" when
// it has none, or nothing can check it): token, token_locked (unlock the
// store), token_unavailable (the macOS Keychain refused the store key) or
// token_missing.
func (s *Server) tokenState(a account.Account) string {
	if a.TokenSecret == "" || s.AccountTokenPresence == nil {
		return ""
	}
	p, err := s.AccountTokenPresence(a)
	switch {
	case err != nil:
		return "token_missing"
	case p == secretchain.Present:
		return "token"
	case p == secretchain.StoredLocked:
		return "token_locked"
	case p == secretchain.StoredUnavailable:
		return "token_unavailable"
	}
	return "token_missing"
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list := s.Accounts.List()
		out := make([]accountView, 0, len(list))
		for _, a := range list {
			v := s.accountView(a)
			if a.IsDefault && a.TokenSecret != "" && s.HostLogin != nil {
				ctx, cancel := context.WithTimeout(r.Context(), hostLoginWait)
				v.HostLogin, v.HostLoginChecking = s.HostLogin(ctx)
				v.HostLoginSetAside = len(s.Accounts.Personal().LoginAside) > 0 // after the check, which can drop one
				cancel()
			}
			out = append(out, v)
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var a account.Account
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields() // a config_dir in the request is an error, not ignored
		if err := dec.Decode(&a); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid account json")
			return
		}
		res, err := s.Accounts.Create(a)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, account.ErrExists) {
				code = http.StatusConflict
			}
			writeErr(w, code, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, s.accountView(res))
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
	switch {
	case name == account.Default+"/token":
		s.handleDefaultToken(w, r)
		return
	case name == account.Default+"/use-own-login":
		s.handleUseOwnLogin(w, r)
		return
	case name == account.BoxAccount+"/combine":
		s.handleCombineAnswer(w, r, true)
		return
	case name == account.BoxAccount+"/keep-separate":
		s.handleCombineAnswer(w, r, false)
		return
	case name == "combine" && r.Method == http.MethodGet: // PUT and DELETE are an account of that name
		s.handleCombineStatus(w)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if name == account.Default {
			s.putDefaultAccount(w, r)
			return
		}
		var body struct {
			TokenSecret     string `json:"token_secret"`
			InheritPersonal bool   `json:"inherit_personal"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields() // provider/name/config_dir are immutable: an error, not silently ignored
		if err := dec.Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid account json")
			return
		}
		prevToken := ""
		for _, a := range s.Accounts.List() {
			if a.Name == name {
				prevToken = a.TokenSecret
			}
		}
		res, err := s.Accounts.Update(name, body.TokenSecret, body.InheritPersonal)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, account.ErrUnknown) {
				code = http.StatusNotFound
			}
			writeErr(w, code, err.Error())
			return
		}
		// Only a real token change touches the quota memory: toggling
		// inherit_personal, say, is the same credential.
		if res.TokenSecret != prevToken {
			s.accountTokenChanged(name, res.ConfigDir)
		}
		writeJSON(w, http.StatusOK, s.accountView(res))
	case http.MethodDelete:
		if who := s.accountInUse(name); who != "" {
			writeErr(w, http.StatusConflict, "account "+name+" is used by "+who)
			return
		}
		configDir := ""
		for _, a := range s.Accounts.List() {
			if a.Name == name {
				configDir = a.ConfigDir
			}
		}
		root, err := s.Accounts.Delete(name)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, account.ErrUnknown) {
				code = http.StatusNotFound
			}
			writeErr(w, code, err.Error())
			return
		}
		s.accountTokenChanged(name, configDir) // its directory stays on disk, its readings must not
		writeJSON(w, http.StatusOK, map[string]string{"left_on_disk": tildePath(s.Home, root)})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// accountInUse names the first profile or live session that references name.
func (s *Server) accountInUse(name string) string {
	if s.Profiles != nil {
		for _, p := range s.Profiles.Views() {
			if p.Account == name {
				return "profile " + p.Name
			}
		}
	}
	if s.API != nil && s.API.Sessions != nil {
		for _, si := range s.API.Sessions.List() {
			if si.Account == name && !si.Exited {
				if si.Name != "" {
					return "session " + si.Name
				}
				return "session " + si.ID
			}
		}
	}
	return ""
}

func tildePath(home, p string) string {
	if home != "" && strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return filepath.Base(filepath.Dir(p)) + "/" + filepath.Base(p)
}

func fileExistsWeb(p string) bool { _, err := os.Stat(p); return err == nil }

// putDefaultAccount is PUT /api/accounts/default: the default account's tick
// (Library slice 2) and nothing else. The body must be exactly
// {"inherit_personal": bool}; any other member, or none, is 400, as for an
// edit the default account never takes. The tick goes to its own file, never
// to accounts.json.
func (s *Server) putDefaultAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InheritPersonal *bool `json:"inherit_personal"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.InheritPersonal == nil {
		writeErr(w, http.StatusBadRequest, "the default account takes only inherit_personal")
		return
	}
	res, err := s.Accounts.SetDefaultInherit(*body.InheritPersonal)
	if err != nil {
		log.Printf("accounts: default account tick: %v", err)
		writeErr(w, http.StatusInternalServerError, "could not save the default account")
		return
	}
	writeJSON(w, http.StatusOK, s.accountView(res))
}

// handleUseOwnLogin is POST /api/accounts/default/use-own-login: Host sessions of
// the default account sign in with this machine's own login again, after the person
// set it aside for the token (session.Manager.UseSavedToken). A new login does that
// by itself (launcher.loginMark), except one the agent describes in the very words
// of the old one. Audited before the change, or refused.
func (s *Server) handleUseOwnLogin(w http.ResponseWriter, r *http.Request) {
	if !checkMutationGuard(w, r) {
		return
	}
	if len(s.Accounts.Personal().LoginAside) > 0 {
		if s.CredAudit == nil {
			writeErrCode(w, http.StatusServiceUnavailable, useOwnLoginNoAudit, "audit_unavailable")
			return
		}
		if err := s.CredAudit.RecordCred(broker.CredEvent{Action: broker.CredLoginTakenBack, Kind: "account", Name: account.Default, Actor: spawnActor(r)}); err != nil {
			log.Printf("accounts: login_taken_back audit: %v", err)
			writeErrCode(w, http.StatusServiceUnavailable, useOwnLoginNoAudit, "audit_unavailable")
			return
		}
		if err := s.Accounts.ClearLoginAside(); err != nil {
			log.Printf("accounts: own login: %v", err)
			writeErr(w, http.StatusInternalServerError, "could not save the default account")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

const useOwnLoginNoAudit = "CuliBox could not record this change, so nothing was changed; retry shortly"

// handleDefaultToken is PUT and DELETE /api/accounts/default/token: the token
// the default account signs boxes in with. A named account's token is a stored
// value the account names; default's also needs its pointer set, so the two are
// one request here, with the stored-value routes' checks, errors and audit.
func (s *Server) handleDefaultToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "PUT, DELETE")
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Creds == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if !storeBrowserOnly(w, r, "changing values in") {
		return
	}
	if r.Method == http.MethodDelete {
		s.removeDefaultToken(w, spawnActor(r))
		return
	}
	value, done, ok := readStoreValue(w, r)
	defer done()
	if !ok {
		return
	}
	s.defaultTokenMu.Lock()
	defer s.defaultTokenMu.Unlock()
	id := s.Accounts.DefaultTokenID()
	// Asked on every save: an entry made since the last one may read the id now.
	if err := s.Creds.SetOwnValue(id, "accounts/"+account.Default+".token_secret", value); err != nil {
		writeCredErr(w, err)
		return
	}
	// The value first, so default never points at nothing. A replace leaves the
	// pointer as it is.
	var err error
	if s.Accounts.Personal().TokenSecret != id {
		_, err = s.Accounts.SetDefaultToken(id)
	}
	s.storeValueChanged(id)
	if err != nil {
		log.Printf("accounts: default account token pointer: %v", err)
		writeErr(w, http.StatusInternalServerError, "the token is saved in the store, but the default account could not be set to use it; save it again")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// removeDefaultToken clears default's pointer, then removes the value: the
// removal is refused while anything reads the value, default included. When it
// fails the pointer comes back, and the login that was set aside for the token
// with it. Else that login is used again, which is recorded once it is so.
func (s *Server) removeDefaultToken(w http.ResponseWriter, actor string) {
	s.defaultTokenMu.Lock()
	defer s.defaultTokenMu.Unlock()
	was := s.Accounts.Personal()
	id := was.TokenSecret
	if id == "" {
		writeCredErr(w, secretstore.ErrNoSuchValue)
		return
	}
	if _, err := s.Accounts.SetDefaultToken(""); err != nil {
		log.Printf("accounts: default account token pointer: %v", err)
		writeErr(w, http.StatusInternalServerError, "could not remove the default account's token")
		return
	}
	// A value already gone is removed: the pointer at it must not stay for good.
	if err := s.Creds.RemoveValue(id); err != nil && !errors.Is(err, secretstore.ErrNoSuchValue) {
		if _, back := s.Accounts.SetDefaultToken(id); back != nil {
			log.Printf("accounts: default account token pointer not restored: %v", back)
			s.defaultTokenChanged()
			writeErr(w, http.StatusInternalServerError, "the token is still in the store, but the default account no longer uses it; save it again")
			return
		}
		for scope, mark := range was.LoginAside {
			if back := s.Accounts.SetLoginAside(scope, mark); back != nil {
				log.Printf("accounts: the login that was set aside is used again: %v", back)
			}
		}
		writeCredErr(w, err)
		return
	}
	s.defaultTokenChanged()
	if len(was.LoginAside) > 0 && s.CredAudit != nil {
		if err := s.CredAudit.RecordCred(broker.CredEvent{Action: broker.CredLoginTakenBack, Kind: "account", Name: account.Default, Actor: actor, Detail: broker.LoginBackNoToken}); err != nil {
			log.Printf("accounts: login_taken_back audit: %v", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
