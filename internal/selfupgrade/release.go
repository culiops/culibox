package selfupgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Repo is the GitHub repository releases come from.
const Repo = "culiops/culibox"

// DefaultAPI is the GitHub REST API root.
const DefaultAPI = "https://api.github.com"

// maxReleaseJSON caps the releases/latest body (1 MiB). A larger body is refused,
// never truncated and parsed.
const maxReleaseJSON = 1 << 20

// lookupTimeout bounds a lookup when the caller passes no client of its own.
const lookupTimeout = 30 * time.Second

const (
	releasePagePrefix = "https://github.com/" + Repo + "/releases/"
	sumsName          = "SHA256SUMS"
)

// digestRE is the digest form the API reports: lowercase hex, 64 digits.
var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Asset is one downloadable file of a release.
type Asset struct {
	Name   string
	URL    string // browser_download_url, always under the release's download prefix
	Digest string // the API digest field, sha256:<64 hex>
	Size   int64
}

// Release is the newest published release and the files this install needs.
type Release struct {
	Tag         string
	NotesURL    string // the release page; "" when GitHub's html_url is not under the repo
	PublishedMs int64  // published_at in Unix milliseconds; 0 when absent or unparsable
	Tarball     Asset  // the archive for the requested GOOS/GOARCH
	Sums        Asset  // SHA256SUMS
}

// AssetName is the archive name a release holds for one platform.
func AssetName(tag, goos, goarch string) string {
	return "culibox_" + strings.TrimPrefix(tag, "v") + "_" + goos + "_" + goarch + ".tar.gz"
}

type apiAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type apiRelease struct {
	Tag        string     `json:"tag_name"`
	Draft      bool       `json:"draft"`
	Prerelease bool       `json:"prerelease"`
	HTMLURL    string     `json:"html_url"`
	Published  string     `json:"published_at"`
	Assets     []apiAsset `json:"assets"`
}

func fail(k Kind, format string, a ...any) error {
	return &Error{Kind: k, Err: fmt.Errorf(format, a...)}
}

// Latest asks GitHub, anonymously, for the newest published release and picks the
// archive for goos/goarch and SHA256SUMS out of it. api is the API root (DefaultAPI
// in production). Every failure is an *Error: Unreachable for a network failure or
// any status but 200, RateLimited for an exhausted limit, BadRelease for an answer
// this installer will not use.
func Latest(ctx context.Context, c *http.Client, api, goos, goarch string) (Release, error) {
	if c == nil {
		c = &http.Client{Timeout: lookupTimeout}
	}
	url := strings.TrimRight(api, "/") + "/repos/" + Repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, fail(Unexpected, "cannot build the release request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.Do(req)
	if err != nil {
		return Release{}, &Error{Kind: Unreachable, Err: fmt.Errorf("cannot reach GitHub: %w", err)}
	}
	defer resp.Body.Close()

	switch {
	case (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
		strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0":
		return Release{}, fail(RateLimited, "GitHub rate limit reached")
	case resp.StatusCode != http.StatusOK:
		return Release{}, fail(Unreachable, "GitHub answered HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseJSON+1))
	if err != nil {
		return Release{}, &Error{Kind: Unreachable, Err: fmt.Errorf("the release answer was cut short: %w", err)}
	}
	if len(body) > maxReleaseJSON {
		return Release{}, fail(BadRelease, "the release answer is larger than %d bytes", maxReleaseJSON)
	}
	return pick(body, goos, goarch)
}

// pick turns the API body into a Release or a BadRelease.
func pick(body []byte, goos, goarch string) (Release, error) {
	var r apiRelease
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&r); err != nil {
		return Release{}, fail(BadRelease, "the release answer is not a release object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return Release{}, fail(BadRelease, "the release answer has data after the object")
	}
	switch {
	case r.Draft:
		return Release{}, fail(BadRelease, "the latest release is a draft")
	case r.Prerelease:
		return Release{}, fail(BadRelease, "the latest release is a pre-release")
	case !ValidTag(r.Tag):
		return Release{}, fail(BadRelease, "the latest release tag %q is not vX.Y.Z", r.Tag)
	}

	rel := Release{Tag: r.Tag}
	if strings.HasPrefix(r.HTMLURL, releasePagePrefix) && plainURL(r.HTMLURL) {
		rel.NotesURL = r.HTMLURL
	}
	if t, err := time.Parse(time.RFC3339, r.Published); err == nil {
		rel.PublishedMs = t.UnixMilli()
	}

	tarName := AssetName(r.Tag, goos, goarch)
	var haveTar, haveSums bool
	for _, a := range r.Assets {
		switch a.Name {
		case tarName:
			if haveTar {
				return Release{}, fail(BadRelease, "the release lists %q twice", tarName)
			}
			haveTar = true
			asset, err := checkAsset(r.Tag, a)
			if err != nil {
				return Release{}, err
			}
			rel.Tarball = asset
		case sumsName:
			if haveSums {
				return Release{}, fail(BadRelease, "the release lists %q twice", sumsName)
			}
			haveSums = true
			asset, err := checkAsset(r.Tag, a)
			if err != nil {
				return Release{}, err
			}
			rel.Sums = asset
		}
	}
	if !haveTar {
		return Release{}, fail(BadRelease, "the release has no %q", tarName)
	}
	if !haveSums {
		return Release{}, fail(BadRelease, "the release has no %q", sumsName)
	}
	return rel, nil
}

// checkAsset accepts an asset only when its digest has the sha256 form and its URL
// is exactly the release's download path for its name.
func checkAsset(tag string, a apiAsset) (Asset, error) {
	if !digestRE.MatchString(a.Digest) {
		return Asset{}, fail(BadRelease, "%q has no sha256 digest in the release answer", a.Name)
	}
	if a.URL != releasePagePrefix+"download/"+tag+"/"+a.Name {
		return Asset{}, fail(BadRelease, "%q is not served from the release's download path", a.Name)
	}
	return Asset{Name: a.Name, URL: a.URL, Digest: a.Digest, Size: a.Size}, nil
}

// plainURL is false for a URL with a dot-dot segment, a space, or a rune that does
// not print (an ASCII or Unicode control, a line separator, a non-ASCII space) or
// that reorders text (a bidi override or isolate): the notes URL is shown as a
// link, so it stays plain.
func plainURL(u string) bool {
	if strings.Contains(u, "..") {
		return false
	}
	for _, r := range u {
		if r == ' ' || !unicode.IsPrint(r) || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}
	return true
}
