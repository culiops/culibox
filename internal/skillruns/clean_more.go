package skillruns

// Spellings close to the credential names of clean.go, and shapes that
// secretshape does not find. They are here and not there: its other users do
// not look for them. Prose names keys and passwords too, so what stands behind a
// name has to look like a value, and every repeat of a tail is bounded or ends
// at a space: a text of a box's choosing must not cost more than its length.

import (
	"regexp"
	"strings"
	"unicode"
)

// closeMark is a name and what of the words behind it makes it a credential.
type closeMark struct {
	name string
	gave func(rest string) bool
}

// matches is a closeMark.gave of a tail alone.
func matches(tail *regexp.Regexp) func(string) bool { return tail.MatchString }

var (
	// The head of a value behind a colon, with the quote that opens it.
	colonHead = regexp.MustCompile("^[*_\"'`]*[ \t]*:[ \t*_]*([\"'`]?)")
	// PWD=/home/u is a shell's folder, not a password.
	pwdTail    = regexp.MustCompile("^[*_\"'`]*[ \t]*=[ \t*_\"'`]*(?:[^\\s*_\"'`=/.~$(]|\\$[^(])")
	flagHead   = regexp.MustCompile("^[ \t]+([\"'`]?)")
	bearerTail = regexp.MustCompile("^[ \t]+[\"'`]?([A-Za-z0-9._~+/=-]{20})")
	// A token alone before the host of an address.
	tokenLoginTail = regexp.MustCompile("^([^\\s/?#@:\"'<>]+)@")
	wholeVariable  = regexp.MustCompile("^" + variable)
	// The word right behind a name, after a separator or a space, with the
	// quote that opens it.
	saidHead = regexp.MustCompile("^[*_\"'`]*(?:[ \t]*[:=]|[ \t])[ \t*_]*([\"'`]?)([A-Za-z]{1,9})")
	// The characters a Bearer value is made of, and those of them that make the
	// path of a file: a slash, and an extension at the end. A token in base64 can
	// hold a slash, but no extension.
	bearerRun = regexp.MustCompile("^[A-Za-z0-9._~+/=-]*")
	filePath  = regexp.MustCompile("^[A-Za-z0-9._~/-]*/[A-Za-z0-9._~-]*\\.[a-z]{1,5}$")
)

// noValue are the words that say a type, or a yes or no: they give nobody
// anything.
var noValue = map[string]bool{
	"string": true, "str": true, "text": true, "bytes": true, "number": true, "boolean": true, "required": true,
	"optional": true, "true": true, "false": true, "yes": true, "no": true, "none": true, "null": true,
	"always": true, "never": true,
}

// saysNoValue reports that all name is given in rest is a word of noValue,
// ended as a variable's name ends. pwd=`pwd` names the command that prints a
// folder.
func saysNoValue(name, rest string) bool {
	m := saidHead.FindStringSubmatch(rest)
	if m == nil {
		return false
	}
	if word := strings.ToLower(m[2]); !noValue[word] && (name != "pwd" || word != "pwd") {
		return false
	}
	after, quoted := rest[len(m[0]):], false
	if m[1] != "" {
		if after, quoted = strings.CutPrefix(after, m[1]); !quoted {
			return false
		}
	}
	return variableEnds(after, quoted)
}

// aPath reports a Bearer value that is the path of a file. One cut at maxValue
// is not told by its end.
func aPath(v string) bool {
	run := bearerRun.FindString(v)
	return len(run) < maxValue && filePath.MatchString(strings.TrimRight(run, "."))
}

// maxValue is how much of a value is looked at: a box writes what it likes, and
// a name can stand a thousand times in one word.
const maxValue = 100

// valueAt is the word at the start of s, at most maxValue of it, and what
// follows it.
func valueAt(s string) (v, after string) {
	head := s[:min(len(s), maxValue)]
	if i := strings.IndexAny(head, spaces+quoteMarks); i >= 0 {
		head = head[:i]
	}
	return head, s[len(head):]
}

// aVariable reports a value that is the name of a variable and no more.
func aVariable(v string) bool {
	m := wholeVariable.FindString(v)
	return m != "" && variableEnds(v[len(m):], false)
}

func hasDigit(s string) bool { return strings.ContainsFunc(s, unicode.IsDigit) }

// secretValue reports a value that is long enough and has a digit, or stands in
// its own quotes; a path and a variable are none. open is the quote before s.
func secretValue(open, s string) bool {
	v, after := valueAt(s)
	if len(v) < 6 || strings.IndexByte("/.~-", v[0]) >= 0 || aVariable(v) {
		return false
	}
	return hasDigit(v) || open != "" && strings.HasPrefix(after, open)
}

// behind is a closeMark.gave: head leads to a secretValue.
func behind(head *regexp.Regexp) func(string) bool {
	return func(rest string) bool {
		m := head.FindStringSubmatch(rest)
		return m != nil && secretValue(m[1], rest[len(m[0]):])
	}
}

// alone reports a value behind a colon that ends its line. A name written as
// code writes it is also given a plain word so.
func alone(rest string) bool {
	m := colonHead.FindString(rest)
	if m == "" {
		return false
	}
	v, after := valueAt(rest[len(m):])
	if len(v) < 6 || strings.IndexByte("$./~<", v[0]) >= 0 {
		return false
	}
	after = strings.TrimLeft(after[:min(len(after), maxValue)], "\"'`*_ \t\r")
	return after == "" || after[0] == '\n'
}

// closeMarks are looked for in lower case; capitalMarks as they are written.
var closeMarks, capitalMarks = func() (lower, capital []closeMark) {
	for _, name := range []string{"api-key", "api key", "secret_key", "clientsecret", "client-secret", "private_key"} {
		lower = append(lower, closeMark{name, matches(setTail)}, closeMark{name, behind(colonHead)})
	}
	for _, name := range []string{"secret_key", "clientsecret", "private_key"} {
		lower = append(lower, closeMark{name, alone})
	}
	lower = append(lower,
		closeMark{"pwd", matches(pwdTail)},
		closeMark{"pwd", behind(colonHead)},
		closeMark{"--password", behind(flagHead)},
		closeMark{"--token", behind(flagHead)},
		closeMark{"bearer", func(rest string) bool {
			m := bearerTail.FindStringSubmatchIndex(rest)
			if m == nil {
				return false
			}
			v, _ := valueAt(rest[m[2]:])
			return hasDigit(v) && !aPath(v)
		}},
		closeMark{"://", func(rest string) bool {
			m := tokenLoginTail.FindStringSubmatch(rest)
			return m != nil && len(m[1]) >= 20 && hasDigit(m[1]) && strings.ContainsFunc(m[1], unicode.IsLetter)
		}},
	)
	capital = []closeMark{{"_PASS", matches(setTail)}, {"_PASS", behind(colonHead)}, {"_PASS", alone}}
	return lower, capital
}()

// A value that counts only on the line of a command or a header is looked for
// once in the whole text, and its line is then looked at: the other way round
// would read a line once for each time the command stands on it.
var (
	curlLogin     = regexp.MustCompile("[ \t](?:-u|--user)(?:[ \t]+|=)?[\"']?([^\\s\"':]+):([^\\s\"']+)")
	cookieSession = regexp.MustCompile("(?i)(?:session|sess|sid|auth)[a-z0-9_.-]*=([^;\\s\"']{8,100})")
)

// lineBefore is the words of the line of s before i, at most reach of them.
func lineBefore(s string, i, reach int) string {
	before := s[max(0, i-reach):i]
	return before[strings.LastIndexByte(before, '\n')+1:]
}

// curlCredential reports a login given to curl. -u 1000:1000 is a user's number.
func curlCredential(s, low string) bool {
	if !strings.Contains(low, "curl") {
		return false
	}
	numbers := func(v string) bool { return strings.Trim(v, "0123456789") == "" }
	for _, m := range curlLogin.FindAllStringSubmatchIndex(s, -1) {
		user, pass := s[m[2]:m[3]], s[m[4]:m[5]]
		before := lineBefore(low, m[0], 300)
		if i := strings.LastIndex(before, "curl"); i >= 0 && !strings.ContainsAny(before[i:], "|;") &&
			!aVariable(pass) && !(numbers(user) && numbers(pass)) {
			return true
		}
	}
	return false
}

// cookieCredential reports a session's cookie in a Cookie header.
func cookieCredential(s, low string) bool {
	if !strings.Contains(low, "cookie") {
		return false
	}
	for _, m := range cookieSession.FindAllStringSubmatchIndex(s, -1) {
		before := lineBefore(low, m[0], 500)
		if i := strings.Index(before, "cookie"); i >= 0 && strings.Contains(before[i:], ":") && hasDigit(s[m[2]:m[3]]) {
			return true
		}
	}
	return false
}

// closeShapes are tokens told by how they begin, stem being that beginning.
var closeShapes = []struct {
	stem string
	at   *regexp.Regexp
}{
	{"npm_", regexp.MustCompile(`^npm_[A-Za-z0-9]{36}`)},
	{"hf_", regexp.MustCompile(`^hf_[A-Za-z0-9]{30}`)},
	{"dop_v1_", regexp.MustCompile(`^dop_v1_[a-f0-9]{40}`)},
	{"AGE-SECRET-KEY-1", regexp.MustCompile(`^AGE-SECRET-KEY-1[0-9A-Z]{40}`)},
	{"hooks.slack.com/", regexp.MustCompile(`^hooks\.slack\.com/services/T[A-Z0-9]{1,20}/B[A-Z0-9]{1,20}/[A-Za-z0-9]{16}`)},
}

// closeTokenAt reports one of closeShapes at the very start of s.
func closeTokenAt(s string) bool {
	for _, t := range closeShapes {
		if strings.HasPrefix(s, t.stem) && t.at.MatchString(s) {
			return true
		}
	}
	return false
}

// hasCloseCredential looks for closeMarks and closeShapes in s.
func hasCloseCredential(s string) bool {
	for _, t := range closeShapes {
		for from := 0; ; {
			i := strings.Index(s[from:], t.stem)
			if i < 0 {
				break
			}
			i, from = from+i, from+i+len(t.stem)
			// Inside a longer word it is no token's beginning.
			if (i == 0 || !tokenByte(s[i-1])) && t.at.MatchString(s[i:]) {
				return true
			}
		}
	}
	// The same length as s, so that a place found in it holds there.
	low := []byte(s)
	for i, c := range low {
		if 'A' <= c && c <= 'Z' {
			low[i] = c + 'a' - 'A'
		}
	}
	l := string(low)
	return hasMark(s, l, closeMarks) || hasMark(s, s, capitalMarks) || curlCredential(s, l) || cookieCredential(s, l)
}

func tokenByte(c byte) bool {
	return c == '_' || c == '-' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func letterOrDigit(c byte) bool { return c != '_' && c != '-' && tokenByte(c) }

// hasMark looks for the names of marks in hay, and judges what follows each in s.
// OLDPWD is no name of a password: it is a shell's last folder.
func hasMark(s, hay string, marks []closeMark) bool {
	for _, m := range marks {
		for from := 0; ; {
			i := strings.Index(hay[from:], m.name)
			if i < 0 {
				break
			}
			i += from
			from = i + len(m.name)
			lastFolder := m.name == "pwd" && strings.HasSuffix(hay[:i], "old") && (i == 3 || !letterOrDigit(hay[i-4]))
			if !lastFolder && m.gave(s[from:]) && !saysNoValue(m.name, s[from:]) {
				return true
			}
		}
	}
	return false
}
