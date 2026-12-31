package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/broker"
)

// A link that shows this machine on another CuliBox also signs one browser in
// here: the page puts a login code in it, and the other machine's page opens
// /login#token=<code>, which login.html posts like a password.

const (
	loginCodesPath  = "/api/login-codes"
	loginCodePrefix = "cbl_"
	loginCodeTTL    = 10 * time.Minute
)

// loginCode is the one code that can sign a browser in. It is in memory only, as
// a hash: a restart ends it, and so does the next one. The zero value is none.
type loginCode struct {
	mu    sync.Mutex
	hash  [sha256.Size]byte
	until time.Time
}

func (c *loginCode) put(plain string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hash, c.until = sha256.Sum256([]byte(plain)), time.Now().Add(loginCodeTTL)
}

// take reports whether plain is the live code, and ends it when it is.
func (c *loginCode) take(plain string) bool {
	got := sha256.Sum256([]byte(plain))
	c.mu.Lock()
	defer c.mu.Unlock()
	if !time.Now().Before(c.until) || subtle.ConstantTimeCompare(got[:], c.hash[:]) != 1 {
		return false
	}
	c.until = time.Time{}
	return true
}

func (c *loginCode) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until = time.Time{}
}

func (s *Server) recordLoginCode(action string) error {
	return s.StatusAudit.RecordCred(broker.CredEvent{Action: action, Kind: "login_code", Name: "server link", Actor: storeActor})
}

// handleLoginCodes makes a code (POST), for this page's signed-in browser only: a
// device token must not turn itself into a sign-in. The code is in this reply and
// nowhere else.
func (s *Server) handleLoginCodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !browserOnly(w, r, statusLinkBrowserOnly) {
		return
	}
	if err := s.recordLoginCode("added"); err != nil {
		log.Printf("login code: make: %v", err)
		writeErrCode(w, http.StatusInternalServerError, statusLinkFailedMsg, "failed")
		return
	}
	code := loginCodePrefix + rand.Text()
	s.loginCode.put(code)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"code": code})
}

func isLoginCode(secret string) bool { return strings.HasPrefix(secret, loginCodePrefix) }

// useLoginCode spends the code. It is gone even when its audit row fails, and
// then nobody is signed in.
func (s *Server) useLoginCode(secret string) bool {
	if !isLoginCode(secret) || !s.loginCode.take(secret) {
		return false
	}
	if err := s.recordLoginCode("used"); err != nil {
		log.Printf("login code: use: %v", err)
		return false
	}
	return true
}
