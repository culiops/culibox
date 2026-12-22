package modelcatalog

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/culiops/culibox/internal/analytics"
)

const (
	// DefaultPricePageURL is the pricing page as markdown.
	DefaultPricePageURL = "https://platform.claude.com/docs/en/about-claude/pricing.md"
	// maxPageBody caps what is read of the answer. A page this size or bigger is
	// not the pricing page (the real one is a small fraction of it) and is refused
	// whole, so a cut-off page is never parsed.
	maxPageBody    = 1 << 20
	maxRedirects   = 3
	requestTimeout = 10 * time.Second
	userAgent      = "culibox-model-catalog"
)

// Checker reads the public pricing page anonymously. Client carries the caller's
// proxy and transport settings; CheckPrices keeps its transport and timeout but
// always applies its own redirect policy and sends no cookie. A nil Client is
// http.DefaultClient, so a forgotten one cannot panic a background goroutine.
type Checker struct {
	Client       *http.Client
	PricePageURL string // default DefaultPricePageURL
	Now          func() time.Time
}

// NewChecker is the production check: the public page, anonymous, 10 s timeout,
// the default transport (which honours HTTPS_PROXY), at most 3 redirects and only
// to the same host.
func NewChecker() Checker {
	return Checker{
		Client:       &http.Client{Timeout: requestTimeout, CheckRedirect: sameHostRedirect},
		PricePageURL: DefaultPricePageURL,
	}
}

func (k Checker) now() time.Time {
	if k.Now == nil {
		return time.Now()
	}
	return k.Now()
}

// sameHostRedirect lets a request follow at most maxRedirects redirects, and only
// to the host it first asked. Refusing one returns the redirect answer itself
// (http.ErrUseLastResponse), which CheckPrices sorts as a bad answer: no error
// text, which would carry the target's address, ever exists.
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects || req.URL.Host != via[0].URL.Host {
		return http.ErrUseLastResponse
	}
	return nil
}

// CheckPrices asks the pricing page and returns the prices section it learned. On
// any failure it returns prev's ReadAt and Entries with the new CheckedAt and a
// class: unreachable (no complete answer: a dial, timeout, TLS or proxy failure, or a
// body cut off), refused (401, 403, 429), bad_answer (any other status, or a
// redirect it will not follow), format_changed (a 200 that is not the page in the
// form analytics.ParsePricePage knows, or is 1 MiB or more). The error itself is
// dropped on purpose: it carries the address.
func (k Checker) CheckPrices(ctx context.Context, prev Prices) Prices {
	now := k.now().UTC()
	fail := func(class string) Prices {
		return Prices{CheckedAt: now, State: class, ReadAt: prev.ReadAt, Entries: prev.Entries}
	}
	client := http.DefaultClient
	if k.Client != nil {
		client = k.Client
	}
	cl := *client
	cl.CheckRedirect, cl.Jar = sameHostRedirect, nil
	url := k.PricePageURL
	if url == "" {
		url = DefaultPricePageURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fail(ClassBadAnswer)
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := cl.Do(req)
	if err != nil {
		return fail(ClassUnreachable)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusTooManyRequests:
		return fail(ClassRefused)
	case resp.StatusCode != http.StatusOK:
		return fail(ClassBadAnswer)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBody))
	if err != nil {
		return fail(ClassUnreachable)
	}
	if len(body) >= maxPageBody {
		return fail(ClassFormatChanged)
	}
	entries, err := analytics.ParsePricePage(body)
	if err != nil || len(entries) == 0 {
		return fail(ClassFormatChanged)
	}
	return Prices{CheckedAt: now, State: ClassOK, ReadAt: now, Entries: entries}
}
