package bundle

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// credentialReason reports a server whose headers, args, url or any other key
// carry a literal credential. Copying it would put that credential into every
// boxed bundle, where the agent can read it: the same leak literal env values
// are refused for. Reasons name the field or flag, never the value, because
// they are recorded in the lock file the box mounts.
//
// This is a heuristic over shapes, not a proof. A secret with no name, no known
// prefix and no random-looking shape (a short opaque url path, say) still gets
// through; keep credentials out of the MCP config rather than relying on it.
func credentialReason(srv mcpServer) (string, bool) {
	if h, ok := srv["headers"].(map[string]any); ok && len(h) > 0 {
		names := make([]string, 0, len(h))
		for n := range h {
			names = append(names, echoName(n))
		}
		sort.Strings(names)
		return "declares literal headers (" + strings.Join(names, ", ") + "); materializing them would write a secret into the bundle", true
	}
	if h, _ := srv["headersHelper"].(string); h != "" {
		return "builds its headers with a host command (headersHelper); that command is a host path and may embed a secret", true
	}
	if u, _ := srv["url"].(string); u != "" {
		if what, ok := urlCredential(u); ok {
			return "url carries " + what + "; materializing it would write a secret into the bundle", true
		}
	}
	if c, _ := srv["command"].(string); c != "" {
		if what, ok := wordsCredential(c); ok {
			return "command carries " + what + "; materializing it would write a secret into the bundle", true
		}
	}
	raw, _ := srv["args"].([]any)
	args := make([]string, len(raw))
	for i, a := range raw {
		args[i] = argString(a)
	}
	if i, what, ok := argsCredential(args); ok {
		return "arg " + strconv.Itoa(i) + " carries " + what + "; materializing it would write a secret into the bundle", true
	}
	// Keys this filter has no rule for (oauth.clientSecret, a misspelled
	// Headers) are copied as-is, so walk everything else too.
	for _, k := range sortedKeys(srv) {
		switch k {
		case "url", "command", "args", "env", "headers", "headersHelper":
			continue
		}
		if tokenShaped.MatchString(k) {
			return "has a key shaped like an API token; materializing it would write a secret into the bundle", true
		}
		if what, ok := deepCredential(k, srv[k]); ok {
			return "key " + echoName(k) + " carries " + what + "; materializing it would write a secret into the bundle", true
		}
	}
	return "", false
}

// argsCredential finds the first of a server's arguments that carries a literal
// credential: its place, and what it is in words that never repeat the value.
func argsCredential(args []string) (i int, what string, ok bool) {
	for i, s := range args {
		var next string
		if i+1 < len(args) {
			next = args[i+1]
		}
		if what, ok := argCredential(s, next); ok {
			return i, what, true
		}
		// sh -c "npx pkg --token X" hides flags inside one arg.
		if strings.ContainsAny(s, " \t") {
			if what, ok := wordsCredential(s); ok {
				return i, what, true
			}
		}
	}
	return 0, "", false
}

// ToolArgsCredential is the rule for an MCP server that runs from a tool: what is
// refused for a server of the host or of a plugin, and a header that was split at
// its spaces, as the page splits what is typed. The others are not asked for the
// split form: they are written as a list, where a name and a colon at the end of
// an argument is most often prose.
func ToolArgsCredential(args []string) (i int, what string, ok bool) {
	if i, what, ok := argsCredential(args); ok {
		return i, what, true
	}
	for i, s := range args {
		if n, what, ok := splitHeader(args[i:min(i+3, len(args))]); ok {
			return i + n, what, true
		}
		words := strings.Fields(s)
		for j := range words {
			if _, what, ok := splitHeader(words[j:]); ok {
				return i, what, true
			}
		}
	}
	return 0, "", false
}

// headerNameArg is a header's name with the start of its value, if that is there.
var headerNameArg = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z0-9-]*)\s*:\s*(\S?)`)

// splitHeader reports whether args begins with a header flag and a credential
// header whose value is in the same or the next argument. n is the header's place.
// A header pasted with its quotes keeps them when it is split at spaces.
func splitHeader(args []string) (n int, what string, ok bool) {
	header, inFlag := strings.CutPrefix(args[0], "--header=")
	if !inFlag {
		if len(args) < 2 || args[0] != "-H" && args[0] != "--header" {
			return 0, "", false
		}
		n, header = 1, args[1]
	}
	h := headerNameArg.FindStringSubmatch(strings.Trim(header, `"'`))
	if h == nil || !secretName(h[1]) && !strings.EqualFold(h[1], "x-key") {
		return 0, "", false
	}
	if h[2] == "" && (n+1 >= len(args) || args[n+1] == "" || strings.HasPrefix(args[n+1], "-")) {
		return 0, "", false // a header without a value
	}
	return n, "the " + echoName(h[1]) + " header", true
}

// ArgsVariable finds the first of a server's arguments that uses ${VAR}
// substitution (unresolvedVar), which no server of a box may.
func ArgsVariable(args []string) (i int, ok bool) {
	i = slices.IndexFunc(args, unresolvedVar.MatchString)
	return max(i, 0), i >= 0
}

func argString(a any) string {
	switch t := a.(type) {
	case string:
		return t
	case float64, bool:
		return fmt.Sprint(t)
	}
	return ""
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// deepCredential walks a value of an unhandled key: a credential-named key with
// a non-empty value, or any token-shaped string, anywhere inside it.
func deepCredential(key string, v any) (string, bool) {
	switch t := v.(type) {
	case string:
		if t != "" && secretName(key) {
			return "a value for " + echoName(key), true
		}
		if tokenShaped.MatchString(t) {
			return "a value shaped like an API token", true
		}
		if t := strings.TrimSpace(t); urlArg.MatchString(t) {
			if what, ok := urlCredential(t); ok {
				return "a url with " + what, true
			}
		}
	case []any:
		for _, e := range t {
			if what, ok := deepCredential(key, e); ok {
				return what, true
			}
		}
	case map[string]any:
		if strings.EqualFold(key, "headers") && len(t) > 0 {
			return "literal headers", true
		}
		for _, k := range sortedKeys(t) {
			if tokenShaped.MatchString(k) {
				return "a key shaped like an API token", true
			}
			if what, ok := deepCredential(k, t[k]); ok {
				return what, true
			}
		}
	}
	return "", false
}

// tokenShaped matches the fixed prefixes of common provider credentials. It
// catches a bare token passed positionally, where no flag name gives it away.
var tokenShaped = regexp.MustCompile(`(sk-[A-Za-z0-9_-]{16,}|sk_(live|test)_[A-Za-z0-9]{16,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|glpat-[A-Za-z0-9_-]{20,}|(AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{35}|fc-[0-9a-f]{24,}|tvly-[A-Za-z0-9-]{16,}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,})`)

// secretWords are name segments that mark a credential. Matched per segment,
// so --max-tokens is not mistaken for one.
var secretWords = map[string]bool{
	"token": true, "secret": true, "password": true, "passwd": true, "pat": true,
	"apikey": true, "bearer": true, "authorization": true, "cookie": true,
	"credential": true, "credentials": true,
}

// pointerWords after a secret word make the name about the secret, not the
// secret itself: --token-limit, --password-file, --cookie-jar.
var pointerWords = map[string]bool{
	"limit": true, "limits": true, "type": true, "budget": true, "count": true,
	"file": true, "path": true, "dir": true, "name": true, "jar": true, "id": true,
	"url": true, "uri": true, "endpoint": true,
}

// nameSegments splits on - _ . and camelCase boundaries, lowercased.
func nameSegments(name string) []string {
	var b strings.Builder
	prev := rune(0)
	for _, r := range name {
		if unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)) {
			b.WriteByte('-')
		}
		b.WriteRune(unicode.ToLower(r))
		prev = r
	}
	return strings.FieldsFunc(b.String(), func(r rune) bool {
		return r == '-' || r == '_' || r == '.'
	})
}

// secretName reports whether a flag, variable, header or key name names a
// credential: a secret word as one segment, or api/access/private + key, unless
// a pointer word follows it.
func secretName(name string) bool {
	segs := nameSegments(name)
	for i, s := range segs {
		hit := secretWords[s] ||
			(s == "key" && i > 0 && (segs[i-1] == "api" || segs[i-1] == "access" || segs[i-1] == "private"))
		if hit && !(i+1 < len(segs) && pointerWords[segs[i+1]]) {
			return true
		}
	}
	return false
}

// secretFlag also counts a bare --key or --auth: as a whole flag name they
// have no other plausible meaning.
func secretFlag(name string) bool {
	l := strings.ToLower(name)
	return secretName(name) || l == "key" || l == "auth"
}

// modeWords are values that pick an auth mode rather than being a secret:
// --auth oauth, --token none.
var modeWords = map[string]bool{
	"none": true, "oauth": true, "oauth2": true, "bearer": true, "basic": true,
	"true": true, "false": true,
}

var pathValue = regexp.MustCompile(`^(~|\.\.?)?/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*/?$`)

// pointerValue is a value that names where a secret lives rather than being
// one: a mode word, or a strictly path-shaped value. Pointing a flag at a file
// is the safe practice. The shape is strict so a secret can't pass by wearing a
// slash: an absolute path needs two segments, and no segment may look random.
// A number is not exempt: --password 123456 is a secret.
func pointerValue(v string) bool {
	if modeWords[strings.ToLower(v)] {
		return true
	}
	if !pathValue.MatchString(v) || tokenShaped.MatchString(v) {
		return false
	}
	var segs []string
	for _, seg := range strings.Split(v, "/") {
		if seg != "" && seg != "~" && seg != "." && seg != ".." {
			segs = append(segs, seg)
		}
	}
	if strings.HasPrefix(v, "/") && len(segs) < 2 {
		return false
	}
	for _, seg := range segs {
		if randomSegment(seg) {
			return false
		}
	}
	return true
}

var (
	flagArg   = regexp.MustCompile(`^--?([A-Za-z][A-Za-z0-9_.-]*)(=(.*))?$`)
	assignArg = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)=(.+)$`)
	headerArg = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z0-9-]*)\s*:\s*\S`)
	schemeArg = regexp.MustCompile(`(?i)^\s*(bearer|basic|token)\s+\S`)
	urlArg    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
)

// argCredential checks one arg; next is the arg after it, the value of a
// "--flag value" pair.
func argCredential(arg, next string) (string, bool) {
	if tokenShaped.MatchString(arg) {
		return "a value shaped like an API token", true
	}
	if schemeArg.MatchString(arg) {
		return "an authorization scheme value", true
	}
	m := flagArg.FindStringSubmatch(arg)
	if m != nil && m[3] != "" {
		// --header=Authorization: Bearer … hides the credential in the value.
		if what, ok := argCredential(m[3], ""); ok {
			return what, true
		}
	}
	if m != nil && secretFlag(m[1]) {
		value := m[3]
		if m[2] == "" && !strings.HasPrefix(next, "-") {
			value = next
		}
		if value != "" && !pointerValue(value) {
			return "a value for --" + echoName(m[1]), true
		}
	}
	if m == nil {
		if a := assignArg.FindStringSubmatch(arg); a != nil && secretName(a[1]) && !pointerValue(a[2]) {
			return "an assignment to " + echoName(a[1]), true
		}
	}
	if h := headerArg.FindStringSubmatch(arg); h != nil && !strings.Contains(arg, "://") &&
		(secretName(h[1]) || strings.EqualFold(h[1], "x-key")) {
		return "the " + echoName(h[1]) + " header", true
	}
	// Only url-shaped pieces are parsed (a list like a,b of origins is split),
	// so the parse-failure refusal is not tripped by prose that mentions ://.
	for _, piece := range strings.FieldsFunc(arg, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if urlArg.MatchString(piece) {
			if what, ok := urlCredential(piece); ok {
				return "a url with " + what, true
			}
		}
	}
	return "", false
}

// wordsCredential runs argCredential over the words of a shell-ish string,
// each with the word after it as its value.
func wordsCredential(s string) (string, bool) {
	words := strings.Fields(s)
	for i, w := range words {
		if w == "export" {
			continue
		}
		var next string
		if i+1 < len(words) {
			next = words[i+1]
		}
		if what, ok := argCredential(strings.Trim(w, `"';`), strings.Trim(next, `"';`)); ok {
			return what, true
		}
	}
	return "", false
}

// URLCredential is urlCredential for callers outside the package (the
// Library's address check). The string names the part that carries the
// credential (whatURLUserinfo, "userinfo (user:password@)"), never its value.
func URLCredential(raw string) (string, bool) { return urlCredential(raw) }

// URLCredentialShapes is URLCredential with the generic "random-looking path
// segment" heuristic switchable. With randomPath false the path is still
// checked for token prefixes (ghp_, glpat-, ...) but not for a long mixed
// letter and digit run, which a normal repository or folder name can match.
func URLCredentialShapes(raw string, randomPath bool) (string, bool) {
	return urlCredentialShapes(raw, randomPath)
}

// SecretShaped reports a value (a percent-decoded path segment, query value or
// fragment) shaped like an API token; generic adds the random-looking-segment
// heuristic.
func SecretShaped(s string, generic bool) bool {
	return tokenShaped.MatchString(s) || (generic && randomSegment(s))
}

// ReachReason is the words for one reach refusal (leaveout.go), for a caller
// that checks one url before any request: the same text a left-out server shows.
// code is a ReachVerdict.Code; host is the name only, never the url.
func ReachReason(code, host string, port int) string {
	return leftOutReason(ReachVerdict{Host: host, Port: port, Code: code})
}

var (
	alnumRun   = regexp.MustCompile(`[A-Za-z0-9]{20,}`)
	base64Like = regexp.MustCompile(`^[A-Za-z0-9_-]{24,}$`)
	gitSHA     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// randomSegment reports the shape of a secret embedded in a path segment
// (mcp.zapier.com/api/mcp/s/<secret>/): an unbroken run of 20+ letters and
// digits mixing both (a lowercase git SHA is exempt), or a 24+ char base64url
// segment mixing upper, lower and digits, which catches a token whose - and _
// split it into short runs. Hyphenated slugs are lowercase and break into short
// runs, so they pass.
func randomSegment(s string) bool {
	for _, r := range alnumRun.FindAllString(s, -1) {
		if gitSHA.MatchString(r) {
			continue
		}
		if strings.ContainsAny(r, "0123456789") && strings.IndexFunc(r, unicode.IsLetter) >= 0 {
			return true
		}
	}
	return base64Like.MatchString(s) && strings.ContainsAny(s, "0123456789") &&
		strings.IndexFunc(s, unicode.IsUpper) >= 0 && strings.IndexFunc(s, unicode.IsLower) >= 0
}

// whatURLUserinfo names a url that carries a user name or password
// (scheme://user:pass@host), for urlCredential and an import's content warning.
const whatURLUserinfo = "userinfo (user:password@)"

// urlCredential reports a url that carries a credential: userinfo of any kind
// (a token is often the bare username), a credential-named query or fragment
// parameter, a token-shaped string anywhere, or a random-looking path segment.
// A url that does not parse is refused: a check that can't see is not a pass.
func urlCredential(raw string) (string, bool) { return urlCredentialShapes(raw, true) }

// whatURLUnparsed is urlCredential's answer for a url it cannot parse: refused
// because it cannot be vouched for, not because a secret was seen in it.
const whatURLUnparsed = "a url that could not be parsed"

func urlCredentialShapes(raw string, randomPath bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if tokenShaped.MatchString(raw) {
		return "a value shaped like an API token", true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return whatURLUnparsed, true
	}
	if u.User != nil {
		return whatURLUserinfo, true
	}
	if what, ok := paramCredential(u.RawQuery); ok {
		return what + " in its query", true
	}
	if what, ok := paramCredential(u.Fragment); ok {
		return what + " in its fragment", true
	}
	if randomPath {
		for _, seg := range strings.Split(u.EscapedPath(), "/") {
			if randomSegment(seg) {
				return "a random-looking path segment", true
			}
		}
	}
	return "", false
}

// queryWords are matched as substrings of a query parameter name (tavilyApiKey,
// access_token, sessionkey); a name ending in "key" counts too (accesskey,
// appkey). querySegments match only as whole name segments, so author and
// design are not mistaken for auth and sig. A query value is never checked for
// randomness, so the name rules lean wide.
var (
	queryWords    = []string{"token", "secret", "passw", "apikey", "cred", "session"}
	querySegments = map[string]bool{"key": true, "auth": true, "sig": true, "signature": true}
	keyNotSecret  = map[string]bool{"monkey": true, "hotkey": true, "turkey": true, "whiskey": true, "jockey": true}
)

// paramCredential splits a raw query (or fragment) itself, on & and ;, so a pair
// url.Query would silently skip (bad escape, ; separator) is still seen.
func paramCredential(raw string) (string, bool) {
	for _, pair := range strings.FieldsFunc(raw, func(r rune) bool { return r == '&' || r == ';' }) {
		name, _, named := strings.Cut(pair, "=")
		if un, err := url.QueryUnescape(name); err == nil {
			name = un
		}
		if !queryNameSecret(name) {
			continue
		}
		// A pair with no = is all value, and an odd name may hide one
		// (apikey%3Dsecret): echo only a plain short name.
		if !named || echoName(name) != name {
			return "a credential-like value", true
		}
		return "a credential (" + name + ")", true
	}
	return "", false
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,40}$`)

// echoName is a user-written name as it may appear in a drop reason: only a
// plain short name that does not itself look like a secret (a whole header
// line pasted as the key, token_<value>). Reasons land in the lock file the
// box mounts.
func echoName(n string) string {
	if !plainName.MatchString(n) || tokenShaped.MatchString(n) || randomSegment(n) {
		return "(name withheld)"
	}
	return n
}

func queryNameSecret(name string) bool {
	l := strings.ToLower(name)
	if strings.HasSuffix(l, "key") && !keyNotSecret[l] {
		return true
	}
	for _, w := range queryWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	for _, seg := range nameSegments(name) {
		if querySegments[seg] {
			return true
		}
	}
	return secretName(name)
}
