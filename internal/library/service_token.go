package library

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
)

// Texts of the refusals the token step makes. Each is one constant so the
// founder can change it in one place. All but StoreLockedText are draft words
// the founder has not seen; the format ones take the server's host.
const (
	// TokenRefusedFormat is for a verify the server answered with 401 or 403
	// (code token_refused).
	TokenRefusedFormat = "%s did not accept this token."
	// TokenCheckFailedFormat is for a verify that failed any other way (code
	// token_check_failed).
	TokenCheckFailedFormat = "CuliBox could not check this token with %s. Try again."
	// TokenGoneFormat is for a chosen token that no longer lists the host, or
	// was deleted, or was never one of the choices (code token_choice).
	TokenGoneFormat = "That token cannot be sent to %s any more. Check the address again."
	// StoreLockedText is for a token whose value sits in the locked credential
	// store (code store_locked). It is the words of the credentials screens
	// (internal/web/credentials_github.go).
	StoreLockedText = "the credential store is locked; unlock it and try again"
)

// TokenChoice is one token entry an add may use for a server: its name and its
// label (shown beside the name). It never holds a value.
type TokenChoice struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// TokenCandidates lists, sorted by name, the token entries of all that may send
// a Bearer token to host: config.StaticToken.SendsBearerTo (an Egress row for
// exactly that host, on port 443, not private). The result is never nil.
func TokenCandidates(all []config.StaticToken, host string) []TokenChoice {
	out := []TokenChoice{}
	for _, t := range all {
		if t.SendsBearerTo(host) {
			out = append(out, TokenChoice{Name: t.Name, Label: t.Label})
		}
	}
	slices.SortFunc(out, func(a, b TokenChoice) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// SetTokens gives the service the live set of token entries and the resolver
// that reads a value. Until it is called, a bearer check lists no token and an
// add of one refuses with token_choice. Both are read fresh on every call, so
// a token added, changed or deleted since a check is seen by the add.
func (s *Service) SetTokens(list func() []config.StaticToken, resolve func(config.KeyRef) ([]byte, error)) {
	s.mu.Lock()
	s.tokens, s.resolveToken = list, resolve
	s.mu.Unlock()
}

// tokenSource is the live token set and the resolver, as set by SetTokens.
func (s *Service) tokenSource() (func() []config.StaticToken, func(config.KeyRef) ([]byte, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokens, s.resolveToken
}

// liveTokens is the token entries now; nil when no source is set.
func (s *Service) liveTokens() []config.StaticToken {
	list, _ := s.tokenSource()
	if list == nil {
		return nil
	}
	return list()
}

func refuseTokenGone(host string) *Refusal {
	return &Refusal{Code: "token_choice", Text: fmt.Sprintf(TokenGoneFormat, host)}
}

func refuseTokenRefused(host string) *Refusal {
	return &Refusal{Code: "token_refused", Text: fmt.Sprintf(TokenRefusedFormat, host)}
}

func refuseTokenCheckFailed(host string) *Refusal {
	return &Refusal{Code: "token_check_failed", Text: fmt.Sprintf(TokenCheckFailedFormat, host)}
}

// chosenToken is the token entry p names, when it is one of the entries that
// may be sent to host now.
func (s *Service) chosenToken(host, name string) (config.StaticToken, bool) {
	all := s.liveTokens()
	if !slices.ContainsFunc(TokenCandidates(all, host), func(c TokenChoice) bool { return c.Name == name }) {
		return config.StaticToken{}, false
	}
	return config.TokenByName(all, name)
}

// addBearer adds an MCP server that asks for a token. c is a copy of the
// staged check, taken under s.mu; the lock is not held while the server is
// asked (a slow server must not stop the rest of the service), so the check is
// looked up again by id afterwards: an add that finds it gone gets
// ErrCheckExpired, and of two adds of one check only the first stores.
//
// In order: the name rules; the token must still be one that may be sent to
// the host; its value is read; the server is asked once, with the value,
// through the host-pinned client (no redirect, no private address); the entry
// is stored with the token's name. The value is never stored, logged or put in
// an error, and the request's Authorization header is removed as soon as the
// answer is in; the bytes themselves are not wiped (the resolver owns its
// slice, and the header's string cannot be), they are left to the collector.
func (s *Service) addBearer(ctx context.Context, c *check, p AddPick, actor string) ([]Entry, error) {
	if err := s.mcpNameErr(p.Name); err != nil {
		return nil, err
	}
	tok, ok := s.chosenToken(c.host, p.Token)
	if !ok {
		return nil, refuseTokenGone(c.host)
	}
	// The verify is network work like a check: it takes one of the places,
	// given back by a defer so a panic cannot keep it.
	err := func() error {
		if !s.takeSlot() {
			return errBusy()
		}
		defer s.freeSlot()
		return s.verifyToken(ctx, c, tok)
	}()
	if err != nil {
		return nil, err
	}

	// What was checked is what is stored: the token is looked up again, in
	// case it changed while the server was asked. (Before s.mu: the token set
	// is read under it.)
	if _, ok := s.chosenToken(c.host, p.Token); !ok {
		return nil, refuseTokenGone(c.host)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.checks[c.id]
	if !ok || cur.at != c.at {
		return nil, ErrCheckExpired
	}
	if s.now().Sub(cur.at) > checkTTL {
		s.dropLocked(cur)
		return nil, ErrCheckExpired
	}
	if err := s.mcpNameErr(p.Name); err != nil {
		return nil, err
	}
	e := Entry{Name: p.Name, Kind: KindMCP, Origin: OriginAdded, FromHost: c.from != nil,
		Source: Source{Type: "url", URL: c.url},
		Needs:  Needs{Hosts: []string{c.host}, Auth: AuthBearer, Token: p.Token}}
	if err := s.st.Add(e, "", actor); err != nil {
		return nil, storeErr(KindMCP, p.Name, err)
	}
	delete(s.checks, c.id)
	added, _ := s.st.Get(KindMCP, p.Name)
	return []Entry{added}, nil
}

// verifyToken asks the server once: the initialize request of the probe, with
// the token as "Authorization: Bearer". 200 with an initialize result is ok; 401
// and 403 are token_refused; anything else (another status, a redirect, a
// private answer, a transport error, a value that cannot be read) is
// token_check_failed; a locked store is store_locked. Its errors carry the host
// and nothing from the request, the answer or the value.
func (s *Service) verifyToken(ctx context.Context, c *check, tok config.StaticToken) error {
	_, resolve := s.tokenSource()
	if resolve == nil {
		return refuseTokenGone(c.host)
	}
	value, err := resolve(tok.Value)
	if err != nil {
		if errors.Is(err, credref.ErrLocked) {
			return &Refusal{Code: "store_locked", Text: StoreLockedText}
		}
		return refuseTokenCheckFailed(c.host)
	}
	hc := s.client(c.host)
	if hc == nil {
		return refuseTokenCheckFailed(c.host)
	}
	defer hc.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	req, err := newInitializeRequest(ctx, c.url)
	if err != nil {
		return refuseTokenCheckFailed(c.host)
	}
	req.Header.Set("Authorization", "Bearer "+string(value))
	resp, err := hc.Do(req)
	// The value has been sent: the request no longer carries the header. (The
	// bytes are not wiped: the resolver owns its slice, a string cannot be.)
	req.Header.Del("Authorization")
	if err != nil {
		if cerr := ctx.Err(); cerr != nil && errors.Is(cerr, context.Canceled) {
			return cerr
		}
		return refuseTokenCheckFailed(c.host)
	}
	defer closeUnread(resp, cancel)
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return refuseTokenRefused(c.host)
	case answersInitialize(resp):
		return nil
	}
	return refuseTokenCheckFailed(c.host)
}
