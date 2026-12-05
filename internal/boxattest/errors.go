package boxattest

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxErrRunes bounds the cause part of (*Error).Error(). A cause may quote text the
// network chose (a certificate's SAN, a sigstore-go error that echoes one), and
// every line `box setup` prints is at most 240 runes.
const maxErrRunes = 200

// Kind is the class of a failed check. The CLI turns a Kind into one FAIL line, so
// the values are fixed vocabulary and never carry text from the network.
type Kind string

const (
	// NoAttestation: GitHub holds no usable attestation for the digest.
	NoAttestation Kind = "no-attestation"
	// WrongSigner: an attestation exists but another identity signed it.
	WrongSigner Kind = "wrong-signer"
	// Invalid: an attestation exists but does not verify.
	Invalid Kind = "invalid"
	// Unreachable: no HTTP answer at all (dial, timeout, TLS or proxy failure).
	Unreachable Kind = "unreachable"
	// RateLimited: GitHub's anonymous limit is used up.
	RateLimited Kind = "rate-limited"
	// Unexpected: any other answer or failure.
	Unexpected Kind = "unexpected"
)

// Error is every failure this package returns.
type Error struct {
	Kind  Kind
	Host  string    // Unreachable: the host:port that failed
	Reset time.Time // RateLimited: when the limit resets; zero when unknown
	Err   error     // the cause; built by this package, so safe to print
}

// Error is "<kind>: <detail>". A string the network supplied (a host, a status text)
// is printed with %q: the line may reach a CI log that reads "::" commands. The
// cause goes through boundText, whatever the kind.
func (e *Error) Error() string {
	switch {
	case e.Kind == Unreachable && e.Host != "":
		return fmt.Sprintf("%s: cannot reach %q", e.Kind, e.Host)
	case e.Kind == Unreachable:
		return fmt.Sprintf("%s: cannot reach GitHub", e.Kind)
	case e.Kind == RateLimited:
		if e.Reset.IsZero() {
			return fmt.Sprintf("%s: GitHub rate limit reached", e.Kind)
		}
		return fmt.Sprintf("%s: GitHub rate limit reached, resets at %s", e.Kind, e.Reset.UTC().Format(time.RFC3339))
	case e.Kind == NoAttestation && e.Err == nil:
		return fmt.Sprintf("%s: GitHub holds no attestation for this digest", e.Kind)
	case e.Err != nil:
		return fmt.Sprintf("%s: %s", e.Kind, boundText(e.Err.Error()))
	}
	return string(e.Kind)
}

// boundText is s with every non-printing rune escaped (a newline, an ANSI escape, a
// bidi override), cut to maxErrRunes runes, the last one "…" when it is cut. This
// package builds causes from fixed text and %q, which this leaves as they are; it is
// the one place that still holds when a cause is not built that way.
func boundText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRuneToASCII(r)
		b.WriteString(q[1 : len(q)-1])
	}
	s = b.String()
	if utf8.RuneCountInString(s) <= maxErrRunes {
		return s
	}
	return string([]rune(s)[:maxErrRunes-1]) + "…"
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }
