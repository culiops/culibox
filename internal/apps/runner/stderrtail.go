package runner

import (
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// noResultReason is the reason of an agent that ended without a final result
// line. classifyAgent makes it; the agent step adds the stderr tail to it.
const noResultReason = "no result line: the agent ended without a final result"

// maxStderrTail is the most of the agent's stderr that goes into a reason.
const maxStderrTail = 400

// tailJoin joins the lines of a stderr tail into one line.
const tailJoin = " | "

// ansiRE matches the terminal escapes: CSI (colour, cursor), OSC (title) and
// the two-byte forms. An OSC that never ends stops at its line, so it cannot
// eat the lines after it.
var ansiRE = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b\n\r]*(?:\x07|\x1b\\\\)?|\x1b[@-Z\\\\-_]")

// isLineSep is every character that ends a line of the tail.
func isLineSep(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0085'
}

// withStderrTail adds the last of the agent's stderr to a reason, as
// "<reason>; its last error output: <tail>". It adds nothing when the tail is
// empty. The tail is the agent's text, not CuliBox's: the token is already
// out of it, and so are the step's egress proxy credentials (env is the step's
// proxy env, whose URLs carry the step principal's password).
func withStderrTail(reason string, res stepbox.Result, token string, env []string) string {
	tail := stderrTail(res.Stderr, res.StderrCut, token, maxStderrTail, proxySecrets(env)...)
	if tail == "" {
		return reason
	}
	return reason + "; its last error output: " + tail
}

// proxySecrets are the parts of a step's proxy env that must not be shown: the
// whole URL of every env value that carries a password, the password as it is
// written in the URL, and the password decoded.
func proxySecrets(env []string) []string {
	var out []string
	for _, kv := range env {
		_, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.Contains(v, "://") {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.User == nil {
			continue
		}
		pass, has := u.User.Password()
		if !has || pass == "" {
			continue
		}
		out = append(out, v, pass)
		if _, raw, ok := strings.Cut(u.User.String(), ":"); ok && raw != pass {
			out = append(out, raw) // the password as the URL spells it (percent-encoded)
		}
	}
	return out
}

// stderrTail is the end of stderr as one safe line, at most max bytes. cut says
// stderr is itself only the end of a longer stream (stepbox kept its last
// bytes), so its first line may be broken.
//
//   - A cut first line is dropped, up to the first line separator of any kind (a
//     token cut in half by the window goes with its broken line).
//   - Escapes and control characters are removed, bytes that are not UTF-8
//     become U+FFFD, and the lines are trimmed and joined with " | ".
//   - The token is taken out, every whole copy, BEFORE the tail is shortened,
//     so the cut can never leave half a token. It comes after the escapes are
//     removed, so a token split by escape codes is found too.
//   - The tail is whole lines from the end, never a line broken by the cut; a
//     last line longer than max is kept by its last max bytes, from a rune start.
func stderrTail(stderr string, cut bool, token string, max int, extra ...string) string {
	if cut {
		i := strings.IndexFunc(stderr, isLineSep)
		if i < 0 {
			return ""
		}
		_, w := utf8.DecodeRuneInString(stderr[i:])
		stderr = stderr[i+w:]
	}
	// Longest first, so a whole URL goes before the password inside it.
	secrets := slices.Clone(extra)
	if token != "" {
		secrets = append(secrets, token)
	}
	sort.SliceStable(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	stderr = ansiRE.ReplaceAllString(strings.ToValidUTF8(stderr, "�"), "")
	var lines []string
	for _, l := range strings.FieldsFunc(stderr, isLineSep) {
		l = strings.TrimSpace(strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
				return -1
			}
			return r
		}, l))
		for _, sec := range secrets {
			l = string(redact([]byte(l), sec))
		}
		if l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 || max <= 0 {
		return ""
	}
	var keep []string
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		n := len(lines[i])
		if len(keep) > 0 {
			n += len(tailJoin)
		}
		if size+n > max {
			break
		}
		keep = append(keep, lines[i])
		size += n
	}
	if len(keep) == 0 { // the last line alone is over max
		last := lines[len(lines)-1]
		start := len(last) - max
		for start < len(last) && !utf8.RuneStart(last[start]) {
			start++
		}
		return strings.TrimSpace(last[start:])
	}
	for i, j := 0, len(keep)-1; i < j; i, j = i+1, j-1 {
		keep[i], keep[j] = keep[j], keep[i]
	}
	return strings.Join(keep, tailJoin)
}
