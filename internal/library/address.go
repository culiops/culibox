package library

import (
	"net/url"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/hostmatch"
)

// maxAddressBytes caps the one address a user types.
const maxAddressBytes = 2048

// Texts of a refusal that are not a reach reason. Each is one constant so the
// founder can change it in one place.
const (
	// SecretInAddressText is [Q4]: a proposal waiting on the founder.
	SecretInAddressText = "This address carries a password or a token. Remove it and try again."
	// AddressNotValidText is for an address that is empty, too long, or whose
	// folder part points outside the repository. A proposal like [Q4].
	AddressNotValidText = "This address is not valid. Check it and try again."
)

// Refusal is a refused add, with the code the API sends and the words the
// user reads. Its Text never holds a part of the address beyond a host and a
// port.
type Refusal struct {
	Code, Text string
	// reason is, for unsafe_content, the plain reason constant the Text was
	// made from: what a blocked candidate's key is read from, never Text.
	reason string
}

func (r *Refusal) Error() string { return r.Text }

// Address is the one https address a user typed, after the first check.
type Address struct {
	Raw  string // the trimmed input
	Host string // normalised host name
	// Repo is the address a git fetch starts from: https://<host><path>, a
	// trailing ".git" and slash trimmed, query and fragment dropped. For a
	// browse address it is the repository part only.
	Repo string
	// Browse is true for a github.com or gitlab.com "tree" address. Ref is the
	// first segment after "tree" and Path the rest, both with percent-encoding
	// undone. A ref can hold slashes, so the split is a guess: Remainder gives
	// the whole text for the fetch to split against the real refs.
	Browse    bool
	Ref, Path string
}

// Remainder is everything after "tree/" in a browse address (Ref and Path
// joined), the text to split against the repository's real refs.
func (a Address) Remainder() string {
	if a.Path == "" {
		return a.Ref
	}
	return a.Ref + "/" + a.Path
}

func reachRefusal(code, host string, port int) *Refusal {
	return &Refusal{Code: "reach", Text: bundle.ReachReason(code, host, port)}
}

func errNotValid() *Refusal {
	return &Refusal{Code: "bad_address", Text: AddressNotValidText}
}

func errSecret() *Refusal {
	return &Refusal{Code: "secret_in_address", Text: SecretInAddressText}
}

// ParseAddress is the first check on an address, made before any request:
// size, secrets, the #409 reach rule (https, port 443, a public name), and the
// shape of a browse address. The error is always a *Refusal.
func ParseAddress(raw string) (Address, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxAddressBytes {
		return Address{}, errNotValid()
	}
	// ASCII only: a raw non-ASCII byte could hide a bidi override, a
	// zero-width or a C1 control in a stored, displayed address. An
	// international host is typed as punycode (xn--...).
	for i := 0; i < len(raw); i++ {
		if raw[i] >= 0x80 {
			return Address{}, errNotValid()
		}
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f {
			return Address{}, reachRefusal(egress.MCPBadURL, "", 0)
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Address{}, reachRefusal(egress.MCPBadURL, "", 0)
	}
	// Secrets first: a refusal must not echo a part of the address, and this
	// one names none. On github.com and gitlab.com a path is a repository or
	// folder name, so only token prefixes count there, not the generic
	// random-looking-segment heuristic; every other host keeps every check.
	name, _ := hostmatch.Normalize(u.Hostname())
	generic := name != "github.com" && name != "gitlab.com"
	if _, ok := bundle.URLCredentialShapes(raw, generic); ok {
		return Address{}, errSecret()
	}
	secret, invalid := decodedSecret(u, generic)
	if secret {
		return Address{}, errSecret()
	}
	if invalid {
		return Address{}, errNotValid()
	}
	// Empty bindings: only the lexical checks of #409 apply (bad url, http,
	// local, port). Whether a host is allowed is not asked here.
	v := egress.MCPReach(config.Bindings{}, raw)
	switch v.Code {
	case egress.MCPBadURL, egress.MCPHTTP, egress.MCPLocal, egress.MCPPort:
		return Address{}, reachRefusal(v.Code, v.Host, v.Port)
	}
	a := Address{Raw: raw, Host: v.Host}
	segs := addrSegments(u.EscapedPath())
	repoSegs := segs
	switch a.Host {
	case "github.com":
		if len(segs) >= 4 && segs[2] == "tree" {
			repoSegs, a.Browse = segs[:2], true
			segs = segs[3:]
		}
	case "gitlab.com":
		for i := 2; i+2 < len(segs); i++ {
			if segs[i] == "-" && segs[i+1] == "tree" {
				repoSegs, a.Browse = segs[:i], true
				segs = segs[i+2:]
				break
			}
		}
	}
	if a.Browse {
		rem, derr := url.PathUnescape(strings.Join(segs, "/"))
		if derr != nil || badRemainder(rem) {
			return Address{}, errNotValid()
		}
		a.Ref, a.Path, _ = strings.Cut(rem, "/")
	}
	// Trim ".git" from the last repository segment only, never from the host.
	if n := len(repoSegs); n > 0 {
		last := repoSegs[n-1]
		if len(last) > 4 && strings.EqualFold(last[len(last)-4:], ".git") {
			last = last[:len(last)-4]
		}
		repoSegs = append(append([]string(nil), repoSegs[:n-1]...), last)
	}
	a.Repo = "https://" + a.Host
	if len(repoSegs) > 0 {
		a.Repo += "/" + strings.Join(repoSegs, "/")
	}
	return a, nil
}

// decodedSecret looks for a token shape hidden behind percent-encoding, one
// part at a time: each path segment, each query key and value, the fragment.
// An escape that does not decode, or a control character hidden in one, makes
// the address invalid; it is never a pass. A part that decodes into text that
// would not parse as a url is not a secret for that reason. Secret wins over
// invalid when both are found.
func decodedSecret(u *url.URL, generic bool) (secret, invalid bool) {
	ctl := func(s string) bool {
		return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
	}
	check := func(dec string, g bool) {
		if ctl(dec) {
			invalid = true
		}
		for _, part := range strings.Split(dec, "/") {
			if bundle.SecretShaped(part, g) {
				secret = true
			}
		}
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		dec, err := url.PathUnescape(seg)
		if err != nil {
			invalid = true
			continue
		}
		check(dec, generic)
	}
	for _, pair := range strings.FieldsFunc(u.RawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		k, v, _ := strings.Cut(pair, "=")
		for _, part := range []string{k, v} {
			dec, err := url.QueryUnescape(part)
			if err != nil {
				invalid = true
				continue
			}
			check(dec, false)
		}
	}
	// url.Parse already decoded the fragment (and refused a bad escape).
	check(u.Fragment, false)
	return secret, invalid
}

// addrSegments splits an escaped url path into segments, dropping empty ones (a
// trailing or doubled slash). The segments stay escaped.
func addrSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// badRemainder reports a decoded browse remainder (ref and folder) that could
// point outside the skill folder or into git's own data: a backslash; a control or non-ASCII byte; an
// empty component (so no absolute path, no "//"); a "." or ".." component; a
// ".git" component in any case, also with trailing dots or spaces.
func badRemainder(s string) bool {
	if strings.ContainsAny(s, "\\") {
		return true
	}
	// ASCII printable only, as the tree walk requires: no NUL or other control,
	// and no non-ASCII byte (zero-width and bidi characters, C1 controls).
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return true
		}
	}
	for _, c := range strings.Split(s, "/") {
		if c == "" || c == "." || c == ".." || strings.EqualFold(strings.TrimRight(c, " ."), ".git") {
			return true
		}
	}
	return false
}
