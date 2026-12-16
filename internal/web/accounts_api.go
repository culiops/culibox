package web

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/secretchain"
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
}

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
			out = append(out, s.accountView(a))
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
