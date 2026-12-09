package selfupgrade

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxErrRunes bounds the cause part of (*Error).Error(). A cause may quote text the
// network chose, and the message reaches the UI and a log.
const maxErrRunes = 200

// Kind is the class of a refused or failed upgrade step. The values are fixed
// vocabulary for callers to branch on. A failure reaches the page and the
// terminal as Error()'s text: the kind and a cause this package wrote. A cause may
// quote short network text (a tag, an asset name) and an OS or network error,
// never a response body; Error escapes it and cuts it to maxErrRunes.
type Kind string

const (
	// Unreachable: no usable answer from GitHub (dial, timeout, TLS, proxy, or a
	// status other than 200 that is not a rate limit).
	Unreachable Kind = "unreachable"
	// RateLimited: GitHub's anonymous limit is used up.
	RateLimited Kind = "rate-limited"
	// BadRelease: GitHub's answer is not a release this installer will use.
	BadRelease Kind = "bad-release"
	// NotRelease: the running binary is not a release build.
	NotRelease Kind = "not-release"
	// NotNewer: the target is not strictly newer than the running version.
	NotNewer Kind = "not-newer"
	// Stale: the latest release is not the one the user confirmed.
	Stale Kind = "stale"
	// NotWritable: the install directory cannot be written by this user.
	NotWritable Kind = "not-writable"
	// Download: the tarball or checksum file could not be fetched in full.
	Download Kind = "download"
	// Checksum: a downloaded file does not match its published digest.
	Checksum Kind = "checksum"
	// Provenance: the build attestation did not verify.
	Provenance Kind = "provenance"
	// Extract: the tarball does not hold what a release holds.
	Extract Kind = "extract"
	// Smoke: the new binary failed its smoke test.
	Smoke Kind = "smoke"
	// Install: replacing the binary failed.
	Install Kind = "install"
	// Unexpected: any other failure.
	Unexpected Kind = "unexpected"
)

// Error is every failure this package returns.
type Error struct {
	Kind Kind
	// NothingChanged is true when the failure happened before anything on disk
	// beside the temp files was touched. The installer sets it; Latest leaves it
	// false. It describes the running install: an existing .prev may have been
	// replaced by a copy of the running binary before a failed final rename.
	NothingChanged bool
	Err            error // the cause; built by this package, so safe to print
}

// Error is "<kind>" or "<kind>: <cause>", the cause escaped and cut to a bounded
// length.
func (e *Error) Error() string {
	if e.Err == nil {
		return string(e.Kind)
	}
	return string(e.Kind) + ": " + boundText(e.Err.Error())
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// boundText is s with every non-printing rune escaped (a newline, an ANSI escape, a
// bidi override), cut to maxErrRunes runes, the last one "…" when it is cut.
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
