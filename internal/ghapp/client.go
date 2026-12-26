package ghapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
)

const (
	defaultBaseURL = "https://api.github.com"
	maxErrLen      = 300
	maxRespBytes   = 1 << 20

	installPageSize = 100 // /app/installations
	installMaxPages = 10
	repoPageSize    = 50 // a repository object is several KB; do caps a body at 1 MiB
	repoMaxPages    = 20

	// MaxListedRepos is the most repository names ListRepos returns.
	MaxListedRepos = repoPageSize * repoMaxPages
)

// slugRe is a GitHub App slug as CuliBox accepts it (lower-case, no slashes).
var slugRe = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,99}$")

// ErrNotInstalled means the App is not installed on the owner (or cannot see
// the repository).
var ErrNotInstalled = errors.New("the GitHub App is not installed on this owner")

// ScopeError is the API's 422: the requested repositories or permissions are
// not something the installation can grant.
type ScopeError struct{ Msg string }

func (e *ScopeError) Error() string { return "token scope refused: " + e.Msg }

// APIError is any other non-2xx answer, or a transport failure (Status 0).
// Msg is the API's own message, capped; it never carries a token or JWT.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string {
	if e.Status == 0 {
		return "api request failed: " + e.Msg
	}
	return fmt.Sprintf("api status %d: %s", e.Status, e.Msg)
}

// Token is an installation access token and when the API says it expires.
type Token struct {
	Value     string
	ExpiresAt time.Time
}

// Client is a minimal REST client for the calls CuliBox needs.
type Client struct {
	BaseURL string       // zero = https://api.github.com
	HTTP    *http.Client // nil = 10 s timeout, redirects never followed
}

func (c Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// do sends one request and returns the status and (bounded) body. Transport
// failures come back as *APIError{Status: 0}.
func (c Client) do(ctx context.Context, method, path, bearer string, body any) (int, []byte, error) {
	base := c.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return 0, nil, &APIError{Msg: "bad request"}
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "agent-box")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		// Report only the cause: url.Error would repeat the URL, which is fine,
		// but the message must never include request headers.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, &APIError{Msg: capMsg(err.Error())}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return 0, nil, &APIError{Msg: "reading response failed"}
	}
	return resp.StatusCode, data, nil
}

func capMsg(s string) string {
	if len(s) > maxErrLen {
		return s[:maxErrLen]
	}
	return s
}

// apiMessage extracts the API's "message" field, capped.
func apiMessage(data []byte) string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &m) != nil || m.Message == "" {
		return "no message"
	}
	return capMsg(m.Message)
}

// InstallationID finds the installation covering owner/repo (App JWT auth).
func (c Client) InstallationID(ctx context.Context, jwt, owner, repo string) (int64, error) {
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/installation"
	status, data, err := c.do(ctx, http.MethodGet, path, jwt, nil)
	if err != nil {
		return 0, err
	}
	switch {
	case status == http.StatusNotFound:
		return 0, ErrNotInstalled
	case status != http.StatusOK:
		return 0, &APIError{Status: status, Msg: apiMessage(data)}
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(data, &out) != nil || out.ID == 0 {
		return 0, &APIError{Status: status, Msg: "malformed installation response"}
	}
	return out.ID, nil
}

// CreateToken mints an installation token limited to repos and perms.
func (c Client) CreateToken(ctx context.Context, jwt string, id int64, repos []string, perms map[string]string) (Token, error) {
	body := struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}{repos, perms}
	return c.createToken(ctx, jwt, id, body)
}

// CreateMetadataToken mints an installation token that can only read
// repository metadata. It names no repositories, so it covers every
// repository the installation reaches.
func (c Client) CreateMetadataToken(ctx context.Context, jwt string, id int64) (Token, error) {
	body := struct {
		Permissions map[string]string `json:"permissions"`
	}{map[string]string{"metadata": "read"}}
	return c.createToken(ctx, jwt, id, body)
}

func (c Client) createToken(ctx context.Context, jwt string, id int64, body any) (Token, error) {
	path := fmt.Sprintf("/app/installations/%d/access_tokens", id)
	status, data, err := c.do(ctx, http.MethodPost, path, jwt, body)
	if err != nil {
		return Token{}, err
	}
	switch status {
	case http.StatusCreated:
	case http.StatusUnprocessableEntity:
		return Token{}, &ScopeError{Msg: apiMessage(data)}
	default:
		return Token{}, &APIError{Status: status, Msg: apiMessage(data)}
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if json.Unmarshal(data, &out) != nil || out.Token == "" {
		return Token{}, &APIError{Status: status, Msg: "malformed token response"}
	}
	return Token{Value: out.Token, ExpiresAt: out.ExpiresAt}, nil
}

// FindInstallation returns the id of the App's installation on owner (App JWT
// auth), matching the account login case-insensitively. It reads at most
// 1000 installations; past that it says so rather than claim "not installed".
func (c Client) FindInstallation(ctx context.Context, jwt, owner string) (int64, error) {
	in, err := c.findInstallation(ctx, jwt, owner)
	return in.ID, err
}

// ghAccount is who owns an App or an installation.
type ghAccount struct {
	Login string `json:"login"`
	Type  string `json:"type"` // unproven: "Organization" or "User"
}

// installationInfo is one entry of /app/installations. Only the id and the
// login are decoded here: a mint shares this search, so nothing else of another
// owner's entry may fail it. The rest is read for the entry that is wanted.
// Permissions is what the owner has accepted.
type installationInfo struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string          `json:"login"`
		Type  json.RawMessage `json:"type"`
	} `json:"account"`
	Permissions json.RawMessage `json:"permissions"`
	SuspendedAt json.RawMessage `json:"suspended_at"` // unproven: null or a time
}

// account is the entry's owner; a type that is not a string reads as unknown.
func (in installationInfo) account() ghAccount {
	a := ghAccount{Login: in.Account.Login}
	if json.Unmarshal(in.Account.Type, &a.Type) != nil {
		a.Type = ""
	}
	return a
}

func (in installationInfo) suspended() bool {
	return len(in.SuspendedAt) > 0 && string(in.SuspendedAt) != "null"
}

func (c Client) findInstallation(ctx context.Context, jwt, owner string) (installationInfo, error) {
	var none installationInfo
	for page := 1; page <= installMaxPages; page++ {
		path := fmt.Sprintf("/app/installations?per_page=%d&page=%d", installPageSize, page)
		status, data, err := c.do(ctx, http.MethodGet, path, jwt, nil)
		if err != nil {
			return none, err
		}
		if status != http.StatusOK {
			return none, &APIError{Status: status, Msg: apiMessage(data)}
		}
		var list []installationInfo
		// A JSON null decodes without error to a nil list: that is not "no
		// installations" ([] is), so it must not read as "not installed".
		if json.Unmarshal(data, &list) != nil || list == nil {
			return none, &APIError{Status: status, Msg: "malformed installations response"}
		}
		for _, in := range list {
			if in.ID != 0 && strings.EqualFold(in.Account.Login, owner) {
				return in, nil
			}
		}
		if len(list) < installPageSize {
			return none, ErrNotInstalled
		}
	}
	return none, &APIError{Msg: "more than 1000 installations; not searched further"}
}

// AppSlug reads the App's own slug (App JWT auth).
func (c Client) AppSlug(ctx context.Context, jwt string) (string, error) {
	var out struct {
		Slug string `json:"slug"`
	}
	if err := c.getApp(ctx, jwt, &out); err != nil {
		return "", err
	}
	if !slugRe.MatchString(out.Slug) {
		return "", &APIError{Status: http.StatusOK, Msg: "malformed app response"}
	}
	return out.Slug, nil
}

// appInfo is what GET /app says about the App itself. Permissions is what the
// App asks for. The slug and the owner are as GitHub sent them: check them
// before use. Unproven against the live API: owner and permissions.
type appInfo struct {
	Slug        string            `json:"slug"`
	Owner       ghAccount         `json:"owner"`
	Permissions map[string]string `json:"permissions"`
}

func (c Client) appInfo(ctx context.Context, jwt string) (appInfo, error) {
	var out appInfo
	if err := c.getApp(ctx, jwt, &out); err != nil {
		return appInfo{}, err
	}
	// Absent is not "asks for nothing" ({} is).
	if out.Permissions == nil {
		return appInfo{}, &APIError{Status: http.StatusOK, Msg: "malformed app response"}
	}
	return out, nil
}

// getApp decodes GET /app (App JWT auth) into out.
func (c Client) getApp(ctx context.Context, jwt string, out any) error {
	status, data, err := c.do(ctx, http.MethodGet, "/app", jwt, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return &APIError{Status: status, Msg: apiMessage(data)}
	}
	if json.Unmarshal(data, out) != nil {
		return &APIError{Status: status, Msg: "malformed app response"}
	}
	return nil
}

// ListRepos lists the repositories an installation token reaches: names that
// are legal repository names, de-duplicated and sorted case-insensitively. It
// reads at most 20 pages of 50; truncated says it stopped at that limit.
func (c Client) ListRepos(ctx context.Context, token string) (names []string, truncated bool, err error) {
	seen := map[string]bool{}
	for page := 1; page <= repoMaxPages; page++ {
		path := fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", repoPageSize, page)
		status, data, err := c.do(ctx, http.MethodGet, path, token, nil)
		if err != nil {
			return nil, false, err
		}
		if status != http.StatusOK {
			return nil, false, &APIError{Status: status, Msg: apiMessage(data)}
		}
		var out struct {
			Repositories []struct {
				Name string `json:"name"`
			} `json:"repositories"`
		}
		if json.Unmarshal(data, &out) != nil {
			return nil, false, &APIError{Status: status, Msg: "malformed repositories response"}
		}
		for _, r := range out.Repositories {
			key := strings.ToLower(r.Name)
			if !config.ValidGitHubRepo(r.Name) || seen[key] {
				continue
			}
			seen[key] = true
			names = append(names, r.Name)
		}
		if len(out.Repositories) < repoPageSize {
			break
		}
		if page == repoMaxPages {
			truncated = true
		}
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	return names, truncated, nil
}

// InstallURL is the page where the App is installed on an account; "" when
// slug is not a plain App slug. It is the only link a mint or an installation
// lookup hands out; AppAccess builds two more (access.go).
func InstallURL(slug string) string {
	if !slugRe.MatchString(slug) {
		return ""
	}
	return installURLPrefix + slug + installURLSuffix
}

const (
	installURLPrefix = "https://github.com/apps/"
	installURLSuffix = "/installations/new"
)

// ValidInstallURL reports whether u is exactly what InstallURL returns for
// some slug.
func ValidInstallURL(u string) bool {
	slug, ok := strings.CutPrefix(u, installURLPrefix)
	if !ok {
		return false
	}
	slug, ok = strings.CutSuffix(slug, installURLSuffix)
	return ok && InstallURL(slug) == u
}

// Revoke invalidates an installation token (authenticated by the token itself).
func (c Client) Revoke(ctx context.Context, token string) error {
	status, data, err := c.do(ctx, http.MethodDelete, "/installation/token", token, nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return &APIError{Status: status, Msg: apiMessage(data)}
	}
	return nil
}
